package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/syprawiki/syprawiki/internal/auth"
	"github.com/syprawiki/syprawiki/internal/config"
	"github.com/syprawiki/syprawiki/internal/storage"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

//go:embed static/*
var assets embed.FS

var mentionPattern = regexp.MustCompile(`@([A-Za-z0-9_-]+)`) // usernames are deployment-defined identifiers
var markdownRenderer = goldmark.New(goldmark.WithExtensions(extension.GFM))

type Server struct {
	config config.Config
	repo   *storage.Repository
	client *http.Client
	logger *log.Logger
}

type target struct {
	Path      string           `json:"path"`
	Revision  string           `json:"revision"`
	Selectors []map[string]any `json:"selectors"`
}

type creator struct {
	Subject  string `json:"subject"`
	Username string `json:"username"`
}

type annotation struct {
	ID        string  `json:"id"`
	Target    target  `json:"target"`
	Creator   creator `json:"creator"`
	Body      string  `json:"body"`
	CreatedAt string  `json:"createdAt"`
	UpdatedAt string  `json:"updatedAt"`
}

type annotationFile struct {
	SchemaVersion int          `json:"schemaVersion"`
	DocumentPath  string       `json:"documentPath"`
	Annotations   []annotation `json:"annotations"`
}

type commentMessage struct {
	ID        string    `json:"id"`
	Creator   creator   `json:"creator"`
	Body      string    `json:"body"`
	Mentions  []creator `json:"mentions"`
	CreatedAt string    `json:"createdAt"`
	UpdatedAt string    `json:"updatedAt,omitempty"`
}

type thread struct {
	ID       string           `json:"id"`
	Target   target           `json:"target"`
	Status   string           `json:"status"`
	Messages []commentMessage `json:"messages"`
}

type commentFile struct {
	SchemaVersion int      `json:"schemaVersion"`
	DocumentPath  string   `json:"documentPath"`
	Comments      []thread `json:"comments"`
}

func New(cfg config.Config, repo *storage.Repository, logger *log.Logger) *Server {
	return &Server{config: cfg, repo: repo, logger: logger, client: &http.Client{Timeout: 10 * time.Second}}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("POST /api/auth/login", s.login)
	mux.HandleFunc("GET /api/auth/session", s.session)
	mux.HandleFunc("POST /api/webhooks/github", s.githubWebhook)
	mux.HandleFunc("GET /api/documents", s.listDocuments)
	mux.HandleFunc("GET /api/document", s.getDocument)
	mux.HandleFunc("GET /api/file", s.getFile)
	mux.HandleFunc("GET /api/history", s.getHistory)
	mux.HandleFunc("GET /api/diff", s.getDiff)
	mux.HandleFunc("POST /api/projects", s.createProject)
	mux.HandleFunc("POST /api/documents/rename", s.renameDocument)
	mux.HandleFunc("POST /api/import", s.importDocument)
	mux.HandleFunc("GET /api/annotations", s.listAnnotations)
	mux.HandleFunc("POST /api/annotations", s.createAnnotation)
	mux.HandleFunc("PATCH /api/annotations/{id}", s.updateAnnotation)
	mux.HandleFunc("DELETE /api/annotations/{id}", s.deleteAnnotation)
	mux.HandleFunc("GET /api/comments", s.listComments)
	mux.HandleFunc("POST /api/comments/threads", s.createThread)
	mux.HandleFunc("PATCH /api/comments/threads/{id}", s.updateThread)
	mux.HandleFunc("POST /api/comments/threads/{id}/messages", s.replyToThread)
	mux.HandleFunc("PATCH /api/comments/threads/{threadID}/messages/{messageID}", s.updateComment)
	mux.HandleFunc("DELETE /api/comments/threads/{threadID}/messages/{messageID}", s.deleteComment)

	public, err := fs.Sub(assets, "static")
	if err != nil {
		panic(err)
	}
	mux.Handle("/", http.FileServer(http.FS(public)))
	return logging(s.logger, mux)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	err := s.repo.EnsureGitRepository()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            ternary(err == nil, "ok", "misconfigured"),
		"storageRepository": s.config.StorageRepo,
		"storageReady":      err == nil,
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	agent, found := config.FindAgentByEmail(s.config.Registry, request.Email)
	if !found {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	isDevelopmentLogin := s.config.DevelopmentAuth && request.Email == s.config.DevelopmentUser && request.Password == s.config.DevelopmentPass
	if !isDevelopmentLogin {
		if err := auth.AuthenticatePAM(s.config.PAMCommand, s.config.Registry.PAM.Service, agent.PAMUser, request.Password); err != nil {
			writeError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
	}
	token, err := auth.CreateToken(agent, s.config.TokenSecret, s.config.TokenTTL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create access token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "expiresIn": int(s.config.TokenTTL.Seconds()), "agent": publicAgent(agent)})
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	_, agent, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": publicAgent(agent)})
}

func (s *Server) listDocuments(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireScope(w, r, "documents.read"); !ok {
		return
	}
	documents, err := s.repo.ListDocuments()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"documents": documents})
}

func (s *Server) getDocument(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireScope(w, r, "documents.read"); !ok {
		return
	}
	documentPath := r.URL.Query().Get("path")
	if _, err := storage.SafeDocumentPath(documentPath); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !storage.IsDocumentPath(documentPath) {
		writeError(w, http.StatusBadRequest, "unsupported document type")
		return
	}
	revision := r.URL.Query().Get("revision")
	if isTextDocument(documentPath) {
		var raw []byte
		var err error
		if revision == "" {
			revision, err = s.repo.Revision()
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, err.Error())
				return
			}
			raw, err = s.repo.ReadDocument(documentPath)
		} else {
			raw, err = s.repo.ReadDocumentRevision(documentPath, revision)
		}
		if err != nil {
			writeError(w, http.StatusNotFound, "document not found")
			return
		}
		result := map[string]any{"path": documentPath, "revision": revision, "kind": "text", "content": string(raw)}
		if isMarkdownDocument(documentPath) {
			rendered, err := renderMarkdown(raw)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "could not render Markdown")
				return
			}
			result["renderedHTML"] = rendered
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if revision == "" {
		var err error
		revision, err = s.repo.Revision()
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": documentPath, "revision": revision, "kind": "binary", "fileURL": "/api/file?path=" + url.QueryEscape(documentPath) + "&revision=" + url.QueryEscape(revision)})
}

func (s *Server) getFile(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireScope(w, r, "documents.read"); !ok {
		return
	}
	documentPath := r.URL.Query().Get("path")
	if _, err := storage.SafeDocumentPath(documentPath); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !storage.IsDocumentPath(documentPath) {
		writeError(w, http.StatusBadRequest, "unsupported document type")
		return
	}
	revision := r.URL.Query().Get("revision")
	var raw []byte
	var err error
	if revision == "" {
		raw, err = s.repo.ReadDocument(documentPath)
	} else {
		raw, err = s.repo.ReadDocumentRevision(documentPath, revision)
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	if contentType := mime.TypeByExtension(filepath.Ext(documentPath)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Content-Disposition", "inline; filename="+strconvQuote(filepath.Base(documentPath)))
	_, _ = w.Write(raw)
}

func (s *Server) getHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireScope(w, r, "documents.read"); !ok {
		return
	}
	documentPath := r.URL.Query().Get("path")
	document, err := s.repo.DocumentHistory(documentPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	collaboration, err := s.repo.CollaborationHistory(documentPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"document": document, "collaboration": collaboration})
}

func (s *Server) getDiff(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireScope(w, r, "documents.read"); !ok {
		return
	}
	documentPath := r.URL.Query().Get("path")
	diff, err := s.repo.DocumentDiff(documentPath, r.URL.Query().Get("revision"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"diff": diff})
}

func (s *Server) importDocument(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "documents.write")
	if !ok {
		return
	}
	if !s.isHuman(claims) {
		writeError(w, http.StatusForbidden, "only the user may save documents directly to main")
		return
	}
	var request struct {
		Path          string `json:"path"`
		ContentBase64 string `json:"contentBase64"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	content, err := base64.StdEncoding.DecodeString(request.ContentBase64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "contentBase64 is invalid")
		return
	}
	revision, err := s.repo.ImportAndCommit(request.Path, content, claims)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"path": request.Path, "revision": revision})
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "documents.write")
	if !ok {
		return
	}
	if !s.isHuman(claims) {
		writeError(w, http.StatusForbidden, "only the owner may create projects")
		return
	}
	var request struct {
		Path string `json:"path"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	revision, err := s.repo.CreateProject(request.Path, claims)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"path": request.Path, "revision": revision})
}

func (s *Server) renameDocument(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "documents.write")
	if !ok {
		return
	}
	if !s.isHuman(claims) {
		writeError(w, http.StatusForbidden, "only the owner may rename documents directly")
		return
	}
	var request struct {
		From          string  `json:"from"`
		To            string  `json:"to"`
		ContentBase64 *string `json:"contentBase64"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	var content []byte
	if request.ContentBase64 != nil {
		decoded, err := base64.StdEncoding.DecodeString(*request.ContentBase64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "contentBase64 is invalid")
			return
		}
		content = decoded
	}
	revision, err := s.repo.RenameDocument(request.From, request.To, content, claims)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": request.To, "revision": revision})
}

func (s *Server) listAnnotations(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireScope(w, r, "documents.read"); !ok {
		return
	}
	documentPath := r.URL.Query().Get("path")
	state, err := s.annotations(documentPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) createAnnotation(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "annotations.write")
	if !ok {
		return
	}
	var request struct {
		Path      string           `json:"path"`
		Selectors []map[string]any `json:"selectors"`
		Body      string           `json:"body"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if strings.TrimSpace(request.Body) == "" || len(request.Selectors) == 0 {
		writeError(w, http.StatusBadRequest, "an annotation requires a body and selection")
		return
	}
	quote := selectorQuote(request.Selectors)
	if quote == "" {
		writeError(w, http.StatusBadRequest, "an annotation requires a text quote selector")
		return
	}
	state, err := s.annotations(request.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	for _, existing := range state.Annotations {
		if existing.Target.Path == request.Path && selectorQuote(existing.Target.Selectors) == quote {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "an annotation already exists for this text quote", "annotation": existing})
			return
		}
	}
	revision, err := s.repo.Revision()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	item := annotation{ID: config.NewEventID(), Target: target{Path: request.Path, Revision: revision, Selectors: request.Selectors}, Creator: actor(claims), Body: request.Body, CreatedAt: now, UpdatedAt: now}
	state.Annotations = append(state.Annotations, item)
	commit, err := s.saveAnnotations(request.Path, state, claims, "Add annotation")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"annotation": item, "revision": commit})
}

func (s *Server) updateAnnotation(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "annotations.write")
	if !ok {
		return
	}
	var request struct {
		Path string `json:"path"`
		Body string `json:"body"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	state, err := s.annotations(request.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	found := false
	for index := range state.Annotations {
		item := &state.Annotations[index]
		if item.ID != r.PathValue("id") {
			continue
		}
		if item.Creator.Subject != claims.Subject {
			writeError(w, http.StatusForbidden, "only the annotation author may edit it")
			return
		}
		item.Body, item.UpdatedAt, found = request.Body, time.Now().UTC().Format(time.RFC3339), true
	}
	if !found {
		writeError(w, http.StatusNotFound, "annotation not found")
		return
	}
	commit, err := s.saveAnnotations(request.Path, state, claims, "Edit annotation")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": commit})
}

func (s *Server) deleteAnnotation(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "annotations.write")
	if !ok {
		return
	}
	documentPath := r.URL.Query().Get("path")
	state, err := s.annotations(documentPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	items := make([]annotation, 0, len(state.Annotations))
	found := false
	for _, item := range state.Annotations {
		if item.ID != r.PathValue("id") {
			items = append(items, item)
			continue
		}
		if item.Creator.Subject != claims.Subject {
			writeError(w, http.StatusForbidden, "only the annotation author may delete it")
			return
		}
		found = true
	}
	if !found {
		writeError(w, http.StatusNotFound, "annotation not found")
		return
	}
	state.Annotations = items
	commit, err := s.saveAnnotations(documentPath, state, claims, "Delete annotation")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": commit})
}

func (s *Server) listComments(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireScope(w, r, "documents.read"); !ok {
		return
	}
	state, err := s.comments(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) createThread(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "comments.write")
	if !ok {
		return
	}
	var request struct {
		Path      string           `json:"path"`
		Selectors []map[string]any `json:"selectors"`
		Body      string           `json:"body"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if strings.TrimSpace(request.Body) == "" {
		writeError(w, http.StatusBadRequest, "a comment body is required")
		return
	}
	state, err := s.comments(request.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	revision, err := s.repo.Revision()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	message := s.message(claims, request.Body)
	item := thread{ID: config.NewEventID(), Target: target{Path: request.Path, Revision: revision, Selectors: request.Selectors}, Status: "open", Messages: []commentMessage{message}}
	state.Comments = append(state.Comments, item)
	commit, err := s.saveComments(request.Path, state, claims, "Start comment thread")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.dispatchMentions(item, message, claims)
	writeJSON(w, http.StatusCreated, map[string]any{"thread": item, "revision": commit})
}

func (s *Server) replyToThread(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "comments.write")
	if !ok {
		return
	}
	var request struct {
		Path string `json:"path"`
		Body string `json:"body"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if strings.TrimSpace(request.Body) == "" {
		writeError(w, http.StatusBadRequest, "a comment body is required")
		return
	}
	state, err := s.comments(request.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var selected *thread
	message := s.message(claims, request.Body)
	for index := range state.Comments {
		if state.Comments[index].ID == r.PathValue("id") {
			state.Comments[index].Messages = append(state.Comments[index].Messages, message)
			selected = &state.Comments[index]
			break
		}
	}
	if selected == nil {
		writeError(w, http.StatusNotFound, "thread not found")
		return
	}
	commit, err := s.saveComments(request.Path, state, claims, "Reply to comment thread")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.dispatchMentions(*selected, message, claims)
	writeJSON(w, http.StatusCreated, map[string]any{"message": message, "revision": commit})
}

func (s *Server) updateThread(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "comments.write")
	if !ok {
		return
	}
	var request struct {
		Path   string `json:"path"`
		Status string `json:"status"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Status != "open" && request.Status != "resolved" {
		writeError(w, http.StatusBadRequest, "status must be open or resolved")
		return
	}
	state, err := s.comments(request.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	found := false
	for index := range state.Comments {
		if state.Comments[index].ID == r.PathValue("id") {
			state.Comments[index].Status = request.Status
			found = true
			break
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "thread not found")
		return
	}
	commit, err := s.saveComments(request.Path, state, claims, "Update comment thread")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": commit})
}

func (s *Server) updateComment(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "comments.write")
	if !ok {
		return
	}
	if !s.isHuman(claims) {
		writeError(w, http.StatusForbidden, "only the user may edit comments")
		return
	}
	var request struct {
		Path string `json:"path"`
		Body string `json:"body"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if strings.TrimSpace(request.Body) == "" {
		writeError(w, http.StatusBadRequest, "a comment body is required")
		return
	}
	state, err := s.comments(request.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var changed *commentMessage
	var selected *thread
	for threadIndex := range state.Comments {
		if state.Comments[threadIndex].ID != r.PathValue("threadID") {
			continue
		}
		selected = &state.Comments[threadIndex]
		for messageIndex := range selected.Messages {
			if selected.Messages[messageIndex].ID == r.PathValue("messageID") {
				selected.Messages[messageIndex].Body = request.Body
				selected.Messages[messageIndex].Mentions = s.mentions(request.Body)
				selected.Messages[messageIndex].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				changed = &selected.Messages[messageIndex]
				break
			}
		}
	}
	if changed == nil || selected == nil {
		writeError(w, http.StatusNotFound, "comment not found")
		return
	}
	commit, err := s.saveComments(request.Path, state, claims, "Edit comment")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.dispatchMentions(*selected, *changed, claims)
	writeJSON(w, http.StatusOK, map[string]any{"revision": commit})
}

func (s *Server) deleteComment(w http.ResponseWriter, r *http.Request) {
	claims, ok := s.requireScope(w, r, "comments.write")
	if !ok {
		return
	}
	if !s.isHuman(claims) {
		writeError(w, http.StatusForbidden, "only the user may delete comments")
		return
	}
	documentPath := r.URL.Query().Get("path")
	state, err := s.comments(documentPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	found := false
	updatedThreads := make([]thread, 0, len(state.Comments))
	for _, currentThread := range state.Comments {
		if currentThread.ID != r.PathValue("threadID") {
			updatedThreads = append(updatedThreads, currentThread)
			continue
		}
		updatedMessages := make([]commentMessage, 0, len(currentThread.Messages))
		for _, message := range currentThread.Messages {
			if message.ID == r.PathValue("messageID") {
				found = true
				continue
			}
			updatedMessages = append(updatedMessages, message)
		}
		if len(updatedMessages) > 0 {
			currentThread.Messages = updatedMessages
			updatedThreads = append(updatedThreads, currentThread)
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "comment not found")
		return
	}
	state.Comments = updatedThreads
	commit, err := s.saveComments(documentPath, state, claims, "Delete comment")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": commit})
}

func (s *Server) annotations(documentPath string) (annotationFile, error) {
	if _, err := storage.SafeDocumentPath(documentPath); err != nil {
		return annotationFile{}, err
	}
	if !storage.IsDocumentPath(documentPath) {
		return annotationFile{}, errors.New("unsupported document type")
	}
	metadata, _ := storage.MetadataPath("annotations", documentPath)
	state := annotationFile{SchemaVersion: 1, DocumentPath: documentPath, Annotations: []annotation{}}
	_, err := s.repo.ReadJSON(metadata, &state)
	return state, err
}

func (s *Server) comments(documentPath string) (commentFile, error) {
	if _, err := storage.SafeDocumentPath(documentPath); err != nil {
		return commentFile{}, err
	}
	if !storage.IsDocumentPath(documentPath) {
		return commentFile{}, errors.New("unsupported document type")
	}
	metadata, _ := storage.MetadataPath("comments", documentPath)
	state := commentFile{SchemaVersion: 1, DocumentPath: documentPath, Comments: []thread{}}
	_, err := s.repo.ReadJSON(metadata, &state)
	return state, err
}

func (s *Server) saveAnnotations(documentPath string, state annotationFile, claims auth.Claims, message string) (string, error) {
	metadata, err := storage.MetadataPath("annotations", documentPath)
	if err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return "", err
	}
	return s.repo.WriteJSONAndCommit(metadata, append(raw, '\n'), claims, message)
}

func (s *Server) saveComments(documentPath string, state commentFile, claims auth.Claims, message string) (string, error) {
	metadata, err := storage.MetadataPath("comments", documentPath)
	if err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return "", err
	}
	return s.repo.WriteJSONAndCommit(metadata, append(raw, '\n'), claims, message)
}

func (s *Server) message(claims auth.Claims, body string) commentMessage {
	return commentMessage{ID: config.NewEventID(), Creator: actor(claims), Body: body, Mentions: s.mentions(body), CreatedAt: time.Now().UTC().Format(time.RFC3339)}
}

func (s *Server) mentions(body string) []creator {
	mentions := []creator{}
	seen := map[string]bool{}
	for _, match := range mentionPattern.FindAllStringSubmatch(body, -1) {
		agent, found := config.FindAgentByUsername(s.config.Registry, match[1])
		if found && !seen[agent.Subject] {
			mentions, seen[agent.Subject] = append(mentions, creator{Subject: agent.Subject, Username: agent.Username}), true
		}
	}
	return mentions
}

func selectorQuote(selectors []map[string]any) string {
	for _, selector := range selectors {
		if selector["type"] != "textQuote" {
			continue
		}
		if exact, ok := selector["exact"].(string); ok {
			return exact
		}
	}
	return ""
}

func (s *Server) dispatchMentions(item thread, message commentMessage, caller auth.Claims) {
	for _, mentioned := range message.Mentions {
		if mentioned.Subject == caller.Subject {
			continue
		}
		agent, found := config.FindAgentByUsername(s.config.Registry, mentioned.Username)
		if !found || agent.Kind != "agent" || !agent.Automation.OnMention || agent.Automation.Endpoint == "" {
			continue
		}
		secret := os.Getenv(agent.Automation.WebhookSecretEnv)
		if secret == "" {
			s.logger.Printf("mention automation for @%s skipped: webhook secret is not configured", agent.Username)
			continue
		}
		payload := map[string]any{"id": config.NewEventID(), "type": "comment.mentioned", "occurredAt": time.Now().UTC().Format(time.RFC3339), "threadID": item.ID, "commentID": message.ID, "documentPath": item.Target.Path, "actor": actor(caller), "api": "/api/comments?path=" + item.Target.Path}
		raw, _ := json.Marshal(payload)
		go s.deliverWebhook(agent, secret, raw)
	}
}

func (s *Server) deliverWebhook(agent config.Agent, secret string, body []byte) {
	request, err := http.NewRequest(http.MethodPost, agent.Automation.Endpoint, strings.NewReader(string(body)))
	if err != nil {
		s.logger.Printf("webhook for @%s: %v", agent.Username, err)
		return
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-SypraWiki-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := s.client.Do(request)
	if err != nil {
		s.logger.Printf("webhook for @%s: %v", agent.Username, err)
		return
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		s.logger.Printf("webhook for @%s returned %s", agent.Username, response.Status)
	}
}

func (s *Server) requireScope(w http.ResponseWriter, r *http.Request, scope string) (auth.Claims, bool) {
	claims, agent, ok := s.requirePrincipal(w, r)
	if !ok {
		return auth.Claims{}, false
	}
	if !auth.HasScope(auth.Claims{Scopes: agent.Scopes}, scope) {
		writeError(w, http.StatusForbidden, "missing scope: "+scope)
		return auth.Claims{}, false
	}
	return claims, true
}

func (s *Server) requirePrincipal(w http.ResponseWriter, r *http.Request) (auth.Claims, config.Agent, bool) {
	value := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if value == r.Header.Get("Authorization") {
		writeError(w, http.StatusUnauthorized, "bearer token required")
		return auth.Claims{}, config.Agent{}, false
	}
	claims, err := auth.VerifyToken(value, s.config.TokenSecret)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return auth.Claims{}, config.Agent{}, false
	}
	agent, found := config.FindAgentByUsername(s.config.Registry, claims.Username)
	if !found || agent.Subject != claims.Subject {
		writeError(w, http.StatusUnauthorized, "agent account is no longer active")
		return auth.Claims{}, config.Agent{}, false
	}
	return claims, agent, true
}

func (s *Server) isHuman(claims auth.Claims) bool {
	principal, found := config.FindAgentByUsername(s.config.Registry, claims.Username)
	return found && principal.Subject == claims.Subject && principal.Kind == "human"
}

func (s *Server) githubWebhook(w http.ResponseWriter, r *http.Request) {
	secret := os.Getenv("GITHUB_WEBHOOK_SECRET")
	if secret == "" {
		writeError(w, http.StatusServiceUnavailable, "GitHub webhook support is not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid webhook payload")
		return
	}
	provided := strings.TrimPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	if provided == r.Header.Get("X-Hub-Signature-256") || !hmac.Equal([]byte(provided), []byte(expected)) {
		writeError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}
	if r.Header.Get("X-GitHub-Event") == "push" {
		if err := s.repo.PullFastForward(); err != nil {
			writeError(w, http.StatusConflict, "storage repository could not fast-forward")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func actor(claims auth.Claims) creator {
	return creator{Subject: claims.Subject, Username: claims.Username}
}
func publicAgent(agent config.Agent) map[string]any {
	return map[string]any{"subject": agent.Subject, "username": agent.Username, "kind": agent.Kind, "scopes": agent.Scopes}
}
func isTextDocument(path string) bool {
	extension := strings.ToLower(filepath.Ext(path))
	return extension != ".pdf" && extension != ".docx"
}
func isMarkdownDocument(path string) bool {
	extension := strings.ToLower(filepath.Ext(path))
	return extension == ".md" || extension == ".markdown"
}
func renderMarkdown(source []byte) (string, error) {
	var rendered bytes.Buffer
	if err := markdownRenderer.Convert(source, &rendered); err != nil {
		return "", err
	}
	return rendered.String(), nil
}
func ternary(condition bool, yes, no string) string {
	if condition {
		return yes
	}
	return no
}
func strconvQuote(value string) string { return `"` + strings.ReplaceAll(value, `"`, "") + `"` }

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request must contain one JSON object")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func logging(logger *log.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		logger.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(started).Round(time.Millisecond))
	})
}
