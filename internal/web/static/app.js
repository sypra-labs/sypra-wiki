const state = { token: localStorage.getItem("syprawiki-token") || sessionStorage.getItem("syprawiki-token"), principal: null, documents: [], current: null, annotations: [], threads: [], selectedText: "", selectionAnchor: null, binaryURL: null };
const $ = (selector) => document.querySelector(selector);
const commandIcons = { Close: "×", Save: "✓", Cancel: "×", Edit: "✎", Delete: "⌫", Reply: "↩", Resolve: "✓", Reopen: "↻" };

async function api(path, options = {}) {
  const response = await fetch(path, { ...options, headers: { "Content-Type": "application/json", ...(state.token ? { Authorization: `Bearer ${state.token}` } : {}), ...(options.headers || {}) } });
  const body = response.headers.get("content-type")?.includes("application/json") ? await response.json() : null;
  if (!response.ok) throw new Error(body?.error || response.statusText);
  return body;
}

async function startSession(agent) {
  state.principal = agent; $("#agent-name").textContent = `@${agent.username}`; $("#login-panel").hidden = true; $("#app-panel").hidden = false;
  $("#new-document").hidden = agent.kind !== "human"; $("#new-project").hidden = agent.kind !== "human"; $("#import-file").parentElement.hidden = agent.kind !== "human";
  await loadDocuments();
}
async function restoreSession() {
  if (!state.token) return;
  try { const result = await api("/api/auth/session"); localStorage.setItem("syprawiki-token", state.token); sessionStorage.removeItem("syprawiki-token"); await startSession(result.agent); }
  catch { state.token = null; localStorage.removeItem("syprawiki-token"); sessionStorage.removeItem("syprawiki-token"); }
}

function escapeHTML(value) { return String(value).replace(/[&<>\"]/g, (character) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[character]); }
function renderInline(value) { return escapeHTML(value).replace(/`([^`]+)`/g, "<code>$1</code>").replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>").replace(/\*([^*]+)\*/g, "<em>$1</em>"); }

function renderMarkdown(content) {
  const output = []; let list = []; let code = null;
  const flushList = () => { if (list.length) output.push(`<ul>${list.map((line) => `<li>${renderInline(line)}</li>`).join("")}</ul>`); list = []; };
  for (const line of content.split("\n")) {
    if (line.startsWith("```")) { flushList(); if (code === null) code = []; else { output.push(`<pre><code>${escapeHTML(code.join("\n"))}</code></pre>`); code = null; } continue; }
    if (code !== null) { code.push(line); continue; }
    const heading = line.match(/^(#{1,6})\s+(.+)$/); const listItem = line.match(/^[-*]\s+(.+)$/);
    if (heading) { flushList(); output.push(`<h${heading[1].length}>${renderInline(heading[2])}</h${heading[1].length}>`); continue; }
    if (listItem) { list.push(listItem[1]); continue; }
    flushList(); if (!line.trim()) continue;
    output.push(line.startsWith("> ") ? `<blockquote>${renderInline(line.slice(2))}</blockquote>` : `<p>${renderInline(line)}</p>`);
  }
  if (code !== null) output.push(`<pre><code>${escapeHTML(code.join("\n"))}</code></pre>`);
  flushList(); return output.join("\n");
}

function panelAnchor(anchor) {
  if (anchor instanceof DOMRect) return anchor;
  if (anchor?.getBoundingClientRect) return anchor.getBoundingClientRect();
  return new DOMRect(window.innerWidth - 380, 80, 0, 0);
}

function showPanel(title, content, anchor) {
  const panel = $("#context-panel"); panel.hidden = false; panel.replaceChildren();
  const heading = document.createElement("h2"); heading.textContent = title;
  const close = actionButton("Close", hidePanel); close.style.float = "right";
  panel.append(close, heading, content);
  const rect = panelAnchor(anchor);
  requestAnimationFrame(() => {
    const width = panel.offsetWidth; const height = panel.offsetHeight;
    let left = rect.right + 12; if (left + width > window.innerWidth - 8) left = rect.left - width - 12;
    left = Math.max(8, Math.min(left, window.innerWidth - width - 8));
    const top = Math.max(8, Math.min(rect.top, window.innerHeight - height - 8));
    panel.style.left = `${left}px`; panel.style.top = `${top}px`;
  });
}

function hidePanel() { $("#context-panel").hidden = true; }

async function loadDocuments() { state.documents = (await api("/api/documents")).documents; renderDocumentList(); }
function renderDocumentList() {
  const filter = $("#document-filter").value.toLowerCase();
  const root = { folders: new Map(), documents: [] };
  for (const path of state.documents.filter((item) => item.toLowerCase().includes(filter))) {
    const segments = path.split("/"); let branch = root;
    for (const segment of segments.slice(0, -1)) {
      if (!branch.folders.has(segment)) branch.folders.set(segment, { folders: new Map(), documents: [] });
      branch = branch.folders.get(segment);
    }
    branch.documents.push({ path, name: segments.at(-1) });
  }
  const renderBranch = (branch) => {
    const fragment = document.createDocumentFragment();
    for (const [name, child] of [...branch.folders.entries()].sort(([left], [right]) => left.localeCompare(right))) {
      const folder = document.createElement("details"); folder.className = "document-folder"; folder.open = true;
      const summary = document.createElement("summary"); summary.textContent = name; folder.append(summary, renderBranch(child)); fragment.append(folder);
    }
    for (const doc of branch.documents.sort((left, right) => left.name.localeCompare(right.name))) {
      const button = document.createElement("button"); button.className = `document-link${doc.path === state.current?.path ? " active" : ""}`; button.textContent = doc.name; tooltip(button, doc.path); button.setAttribute("aria-current", doc.path === state.current?.path ? "page" : "false"); button.onclick = () => openDocument(doc.path).catch(showError); fragment.append(button);
    }
    return fragment;
  };
  $("#documents").replaceChildren(renderBranch(root));
}

async function loadCollaboration() {
  const [annotations, comments] = await Promise.all([api(`/api/annotations?path=${encodeURIComponent(state.current.path)}`), api(`/api/comments?path=${encodeURIComponent(state.current.path)}`)]);
  state.annotations = annotations.annotations; state.threads = comments.comments;
}

async function openDocument(path, revision = "") {
  const suffix = revision ? `&revision=${encodeURIComponent(revision)}` : "";
  state.current = await api(`/api/document?path=${encodeURIComponent(path)}${suffix}`); hidePanel(); renderDocumentList();
  $("#document-context").hidden = false; $("#document-path").textContent = state.current.path; $("#document-revision").textContent = `@${state.current.revision.slice(0, 7)}`;
  $("#document-actions").hidden = false; $("#annotate-selection").hidden = true; $("#comment-selection").hidden = true; $("#show-current").hidden = !revision;
  $("#edit-document").hidden = state.current.kind !== "text" || state.principal?.kind !== "human" || Boolean(revision);
  $("#move-document").hidden = state.principal?.kind !== "human" || Boolean(revision);
  if (state.binaryURL) URL.revokeObjectURL(state.binaryURL);
  if (state.current.kind === "text") {
    await loadCollaboration(); $("#document").className = "document-rendered"; $("#document").innerHTML = state.current.renderedHTML || renderMarkdown(state.current.content); decorateCollaboration();
  } else {
    const response = await fetch(state.current.fileURL, { headers: { Authorization: `Bearer ${state.token}` } }); if (!response.ok) throw new Error("Could not retrieve document file");
    state.binaryURL = URL.createObjectURL(await response.blob()); $("#document").className = "document-preview"; $("#document").innerHTML = `<iframe title="${escapeHTML(path)}" src="${state.binaryURL}"></iframe>`;
  }
}

function quoteFor(item) { return item.target?.selectors?.find((selector) => selector.type === "textQuote")?.exact || ""; }
function decorateQuote(quote, className, handler) {
  if (!quote) return false;
  const walker = document.createTreeWalker($("#document"), NodeFilter.SHOW_TEXT); let node;
  while ((node = walker.nextNode())) {
    const index = node.nodeValue.indexOf(quote); if (index < 0) continue;
    const range = document.createRange(); range.setStart(node, index); range.setEnd(node, index + quote.length);
    const marker = document.createElement("span"); marker.className = className; marker.tabIndex = 0; marker.setAttribute("role", "button");
    marker.onclick = (event) => { event.stopPropagation(); handler(marker); };
    marker.onkeydown = (event) => { if (event.key === "Enter" || event.key === " ") { event.preventDefault(); handler(marker); } };
    range.surroundContents(marker); return true;
  }
  return false;
}
function decorateCollaboration() {
  for (const annotation of state.annotations) decorateQuote(quoteFor(annotation), "annotation-marker", (anchor) => showAnnotation(annotation.id, anchor));
  for (const thread of state.threads) if (thread.target.selectors?.length) decorateQuote(quoteFor(thread), "comment-marker", (anchor) => showThread(thread.id, anchor));
}

function tooltip(button, label) { button.dataset.tooltip = label; button.setAttribute("aria-label", label); return button; }
function actionButton(label, callback, type = "button") { const button = document.createElement("button"); button.type = type; button.onclick = callback; tooltip(button, label); const icon = commandIcons[label]; if (icon) { button.className = "icon-button"; button.textContent = icon; } else button.textContent = label; return button; }
function actions(...buttons) { const row = document.createElement("div"); row.className = "panel-actions"; row.append(...buttons); return row; }

function showAnnotation(id, anchor) {
  const annotation = state.annotations.find((item) => item.id === id); if (!annotation) return;
  const panel = document.createElement("div"); panel.innerHTML = `<strong>@${escapeHTML(annotation.creator.username)}</strong><p>${escapeHTML(annotation.body)}</p>`;
  if (annotation.creator.subject === state.principal?.subject) panel.append(actions(actionButton("Edit", () => editAnnotation(annotation, anchor)), actionButton("Delete", () => deleteAnnotation(annotation, anchor))));
  showPanel("Annotation", panel, anchor);
}

function showThread(id, anchor) {
  const thread = state.threads.find((item) => item.id === id); if (!thread) return;
  const panel = document.createElement("div"); panel.innerHTML = `<p><strong>${escapeHTML(thread.status)}</strong></p>`;
  for (const message of thread.messages) {
    const block = document.createElement("div"); block.className = "message"; block.innerHTML = `<strong>@${escapeHTML(message.creator.username)}</strong><br>${escapeHTML(message.body)}`;
    if (state.principal?.kind === "human") block.append(actions(actionButton("Edit", () => editComment(thread, message, anchor)), actionButton("Delete", () => deleteComment(thread, message, anchor))));
    panel.append(block);
  }
  panel.append(actions(actionButton("Reply", () => replyTo(thread, anchor)), actionButton(thread.status === "resolved" ? "Reopen" : "Resolve", () => updateThreadStatus(thread, anchor))));
  showPanel("Comment thread", panel, anchor);
}

function textForm(title, initialValue, anchor, save) {
  const form = document.createElement("form"); const input = document.createElement("textarea"); const submit = actionButton("Save", () => {}, "submit"); input.value = initialValue; input.required = true; form.append(input, actions(submit, actionButton("Cancel", hidePanel)));
  form.onsubmit = async (event) => { event.preventDefault(); const value = input.value.trim(); if (!value) return; await save(value); };
  showPanel(title, form, anchor); input.focus();
}

function inputForm(title, initialValue, anchor, save) {
  const form = document.createElement("form"); const input = document.createElement("input"); const submit = actionButton("Save", () => {}, "submit");
  input.value = initialValue; input.required = true; form.append(input, actions(submit, actionButton("Cancel", hidePanel)));
  form.onsubmit = async (event) => { event.preventDefault(); const value = input.value.trim(); if (!value) return; await save(value); };
  showPanel(title, form, anchor); input.focus(); input.select();
}

function openComposer(kind, selectors, anchor) {
  textForm(kind === "annotation" ? "Add annotation" : "Add comment", "", anchor, async (body) => {
    const endpoint = kind === "annotation" ? "/api/annotations" : "/api/comments/threads";
    const result = await api(endpoint, { method: "POST", body: JSON.stringify({ path: state.current.path, selectors, body }) });
    window.getSelection().removeAllRanges(); state.selectedText = ""; await openDocument(state.current.path);
    if (kind === "annotation") showAnnotation(result.annotation.id, anchor); else showThread(result.thread.id, anchor);
  });
}

function selectionSelectors() {
  const exact = state.selectedText; const start = state.current.content.indexOf(exact); if (start < 0) return [];
  const before = state.current.content.slice(0, start); const headings = [...before.matchAll(/^#{1,6}\s+(.+)$/gm)];
  const selectors = [{ type: "textQuote", exact, prefix: state.current.content.slice(Math.max(0, start - 40), start), suffix: state.current.content.slice(start + exact.length, start + exact.length + 40) }, { type: "textPosition", start, end: start + exact.length }];
  if (headings.length) selectors.unshift({ type: "heading", value: headings.at(-1)[1] }); return selectors;
}
function annotateSelection() {
  const selectors = selectionSelectors(); if (!selectors.length) return showError(new Error("The selected text is no longer available"));
  const quote = selectors.find((selector) => selector.type === "textQuote")?.exact; const existing = state.annotations.find((annotation) => quoteFor(annotation) === quote);
  if (existing) return showAnnotation(existing.id, state.selectionAnchor);
  openComposer("annotation", selectors, state.selectionAnchor);
}
function commentOnSelection() { const selectors = selectionSelectors(); if (!selectors.length) return showError(new Error("The selected text is no longer available")); openComposer("comment", selectors, state.selectionAnchor); }
function commentOnDocument(anchor) { openComposer("comment", [], anchor); }
function showDocumentThreads(anchor) {
  const panel = document.createElement("div"); const threads = state.threads.filter((thread) => !thread.target.selectors?.length);
  if (!threads.length) panel.textContent = "No document-level comments.";
  for (const thread of threads) panel.append(actionButton(`${thread.status}: ${thread.messages[0]?.body || "Comment"}`, () => showThread(thread.id, anchor)));
  showPanel("Document comments", panel, anchor);
}

function replyTo(thread, anchor) { textForm("Reply", "", anchor, async (body) => { await api(`/api/comments/threads/${thread.id}/messages`, { method: "POST", body: JSON.stringify({ path: state.current.path, body }) }); await openDocument(state.current.path); showThread(thread.id, anchor); }); }
function updateThreadStatus(thread, anchor) { const status = thread.status === "resolved" ? "open" : "resolved"; api(`/api/comments/threads/${thread.id}`, { method: "PATCH", body: JSON.stringify({ path: state.current.path, status }) }).then(() => openDocument(state.current.path).then(() => showThread(thread.id, anchor))).catch(showError); }
function editAnnotation(annotation, anchor) { textForm("Edit annotation", annotation.body, anchor, async (body) => { await api(`/api/annotations/${annotation.id}`, { method: "PATCH", body: JSON.stringify({ path: state.current.path, body }) }); await openDocument(state.current.path); showAnnotation(annotation.id, anchor); }); }
function deleteAnnotation(annotation) { if (confirm("Delete this annotation?")) api(`/api/annotations/${annotation.id}?path=${encodeURIComponent(state.current.path)}`, { method: "DELETE" }).then(() => openDocument(state.current.path)).catch(showError); }
function editComment(thread, message, anchor) { textForm("Edit comment", message.body, anchor, async (body) => { await api(`/api/comments/threads/${thread.id}/messages/${message.id}`, { method: "PATCH", body: JSON.stringify({ path: state.current.path, body }) }); await openDocument(state.current.path); showThread(thread.id, anchor); }); }
function deleteComment(thread, message) { if (confirm("Delete this comment?")) api(`/api/comments/threads/${thread.id}/messages/${message.id}?path=${encodeURIComponent(state.current.path)}`, { method: "DELETE" }).then(() => openDocument(state.current.path)).catch(showError); }

async function showHistory(anchor) {
  const history = await api(`/api/history?path=${encodeURIComponent(state.current.path)}`); const panel = document.createElement("div");
  const title = document.createElement("strong"); title.textContent = "Document"; panel.append(title);
  for (const revision of history.document) panel.append(actionButton(`${revision.subject || revision.id.slice(0, 7)} — ${revision.author}`, () => openDocument(state.current.path, revision.id).catch(showError)));
  if (history.collaboration.length) { const label = document.createElement("strong"); label.textContent = "Collaboration"; panel.append(label); for (const revision of history.collaboration) panel.append(document.createTextNode(`${revision.subject} — ${revision.author}`)); }
  showPanel("History", panel, anchor);
}
function renderDiff(diff) { if (!diff) return "<p>No document changes are available.</p>"; return `<pre class="diff">${diff.split("\n").map((line) => { const escaped = escapeHTML(line); if (line.startsWith("+") && !line.startsWith("+++")) return `<span class="diff-added">${escaped}</span>`; if (line.startsWith("-") && !line.startsWith("---")) return `<span class="diff-removed">${escaped}</span>`; if (line.startsWith("@@") || line.startsWith("diff ") || line.startsWith("+++ ") || line.startsWith("--- ")) return `<span class="diff-meta">${escaped}</span>`; return escaped; }).join("\n")}</pre>`; }
async function showLatestChanges() { const result = await api(`/api/diff?path=${encodeURIComponent(state.current.path)}`); hidePanel(); $("#document").innerHTML = `<h2>Latest changes</h2>${renderDiff(result.diff)}`; }

function encodeContent(value) { const bytes = new TextEncoder().encode(value); let binary = ""; for (const byte of bytes) binary += String.fromCharCode(byte); return btoa(binary); }
function editorPath(value) { const path = value.trim(); return path && !/\.[A-Za-z0-9]+$/.test(path) ? `${path}.md` : path; }
function openEditor(path = "", content = "") {
  const originalPath = path;
  hidePanel(); $("#document-actions").hidden = false; $("#document-context").hidden = false; $("#document-path").textContent = path || "New document"; $("#document-revision").textContent = ""; $("#document").className = "document-editor"; $("#document").innerHTML = `<form class="editor"><label>Repository path <input id="editor-path" required value="${escapeHTML(path)}" placeholder="projects/example/notes.md"></label><label>Document <textarea id="editor-content"></textarea></label><p id="editor-error" class="error" role="alert"></p><div><button id="save-editor" class="icon-button" type="submit" aria-label="Save to main" data-tooltip="Save to main">✓</button><button class="icon-button" type="button" id="cancel-editor" aria-label="Cancel editing" data-tooltip="Cancel editing">×</button></div></form>`; $("#editor-content").value = content;
  $(".editor").onsubmit = async (event) => { event.preventDefault(); const destination = editorPath($("#editor-path").value); const error = $("#editor-error"); const save = $("#save-editor"); error.textContent = ""; if (!destination) { error.textContent = "A repository path is required."; return; } save.disabled = true; try { const contentBase64 = encodeContent($("#editor-content").value); if (originalPath && destination !== originalPath) { await api("/api/documents/rename", { method: "POST", body: JSON.stringify({ from: originalPath, to: destination, contentBase64 }) }); } else { await api("/api/import", { method: "POST", body: JSON.stringify({ path: destination, contentBase64 }) }); } await loadDocuments(); await openDocument(destination); } catch (saveError) { error.textContent = saveError.message || "Could not save the document."; save.disabled = false; } };
  $("#cancel-editor").onclick = () => state.current ? openDocument(state.current.path) : $("#document").replaceChildren();
}
function createProject(anchor) {
  inputForm("Create project", "projects/", anchor, async (path) => { await api("/api/projects", { method: "POST", body: JSON.stringify({ path }) }); await loadDocuments(); hidePanel(); });
}
function moveDocument(anchor) {
  const filename = state.current.path.split("/").at(-1);
  inputForm("Move document", `projects/${filename}`, anchor, async (to) => { const result = await api("/api/documents/rename", { method: "POST", body: JSON.stringify({ from: state.current.path, to }) }); await loadDocuments(); await openDocument(result.path); });
}
async function importFile(file) { const path = prompt("Storage-repository path:", file.name); if (!path) return; const bytes = new Uint8Array(await file.arrayBuffer()); let binary = ""; for (const byte of bytes) binary += String.fromCharCode(byte); await api("/api/import", { method: "POST", body: JSON.stringify({ path, contentBase64: btoa(binary) }) }); await loadDocuments(); await openDocument(path); }
function showError(error) { alert(error.message || error); }

$("#login-form").onsubmit = async (event) => { event.preventDefault(); $("#login-error").textContent = ""; const form = new FormData(event.currentTarget); try { const result = await api("/api/auth/login", { method: "POST", body: JSON.stringify({ email: form.get("email"), password: form.get("password") }) }); state.token = result.token; localStorage.setItem("syprawiki-token", result.token); sessionStorage.removeItem("syprawiki-token"); await startSession(result.agent); } catch (error) { $("#login-error").textContent = error.message; } };
$("#document-filter").oninput = renderDocumentList;
$("#new-document").onclick = () => openEditor();
$("#new-project").onclick = (event) => createProject(event.currentTarget);
$("#edit-document").onclick = () => openEditor(state.current.path, state.current.content);
$("#move-document").onclick = (event) => moveDocument(event.currentTarget);
$("#comment-document").onclick = (event) => commentOnDocument(event.currentTarget);
$("#show-document-comments").onclick = (event) => showDocumentThreads(event.currentTarget);
$("#show-history").onclick = (event) => showHistory(event.currentTarget).catch(showError);
$("#show-latest-changes").onclick = () => showLatestChanges().catch(showError);
$("#show-current").onclick = () => openDocument(state.current.path).catch(showError);
$("#comment-selection").onclick = commentOnSelection;
$("#annotate-selection").onclick = annotateSelection;
$("#import-file").onchange = (event) => { const [file] = event.target.files; if (file) importFile(file).catch(showError); event.target.value = ""; };
document.addEventListener("selectionchange", () => { if (!state.current || state.current.kind !== "text") return; const selection = window.getSelection(); const selected = selection?.toString().trim() || ""; const inDocument = selection?.anchorNode && $("#document").contains(selection.anchorNode); state.selectedText = inDocument ? selected : ""; state.selectionAnchor = selection?.rangeCount ? selection.getRangeAt(0).getBoundingClientRect() : null; $("#annotate-selection").hidden = !state.selectedText; $("#comment-selection").hidden = !state.selectedText; });
$("#logout").onclick = () => { localStorage.removeItem("syprawiki-token"); sessionStorage.removeItem("syprawiki-token"); location.reload(); };
restoreSession();
