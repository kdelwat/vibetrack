// Task tracker SPA — vanilla JS, no framework, no build step.
// Talks to the Go JSON API; refetches /api/state after every mutation.

const $ = (sel, root = document) => root.querySelector(sel);

const state = {
  nodes: [],
  queue: [],
  byId: new Map(),
  collapsed: new Set(JSON.parse(localStorage.getItem('tracker.collapsed') || '[]')),
  showAllQueue: false,
  dragId: null,
};

// Local calendar dates as YYYY-MM-DD (server derives tiers with the same local
// clock, so the client's chips stay consistent).
function dateStr(d) {
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  return `${d.getFullYear()}-${m}-${day}`;
}
const TODAY = dateStr(new Date());
const CUTOFF = dateStr(new Date(Date.now() + 3 * 86400000));

async function api(method, path, body) {
  const opts = { method, headers: {} };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  const resp = await fetch(path, opts);
  let data = null;
  try { data = await resp.json(); } catch { /* empty body */ }
  return { status: resp.status, data };
}

function childrenOf(parentId) {
  const p = parentId ?? null;
  return state.nodes
    .filter((n) => (n.parentId ?? null) === p)
    .sort((a, b) => a.ord - b.ord);
}

// --- fetch + render ----------------------------------------------------------

async function refresh() {
  const { status, data } = await api('GET', '/api/state');
  if (status !== 200) return;
  state.nodes = data.nodes;
  state.queue = data.queue;
  state.byId = new Map(data.nodes.map((n) => [n.id, n]));
  render();
}

function render() {
  renderTree();
  renderQueue();
}

function renderTree() {
  const tree = $('#tree');
  tree.textContent = '';
  const frag = document.createDocumentFragment();
  for (const n of childrenOf(null)) appendRow(frag, n);
  tree.appendChild(frag);
}

function appendRow(parentEl, n) {
  const row = document.createElement('div');
  row.className = 'row' + (n.blocked ? ' blocked' : '');
  row.dataset.id = n.id;
  row.draggable = true;
  row.tabIndex = 0;
  row.style.paddingLeft = `${6 + n.depth * 20}px`;
  parentEl.appendChild(row);

  const collapsed = state.collapsed.has(n.id);
  const hasKids = n.openChildren > 0;

  const caret = document.createElement('span');
  caret.className = 'caret' + (hasKids ? '' : ' leaf');
  caret.textContent = hasKids ? (collapsed ? '▸' : '▾') : '';
  caret.title = hasKids ? (collapsed ? 'Expand' : 'Collapse') : '';
  if (hasKids) caret.addEventListener('click', () => toggleCollapse(n.id));
  row.appendChild(caret);

  const title = document.createElement('span');
  title.className = 'title';
  title.textContent = n.title || 'Untitled';
  title.title = n.title;
  title.addEventListener('click', () => startRename(row, n, title));
  row.appendChild(title);

  for (const [cls, text] of chipsFor(n, collapsed)) {
    const chip = document.createElement('span');
    chip.className = 'chip ' + cls;
    chip.textContent = text;
    row.appendChild(chip);
  }

  const actions = document.createElement('span');
  actions.className = 'actions';
  row.appendChild(actions);
  actions.appendChild(iconBtn('＋', 'Add child', () => addChild(n.id)));
  actions.appendChild(iconBtn('✓', 'Close', () => closeNode(n)));
  actions.appendChild(iconBtn('P', n.priority ? `Priority: ${n.priority}` : 'Set priority (unset → high → low)', () => cyclePriority(n)));
  actions.appendChild(iconBtn('🚫', n.manuallyBlocked ? 'Unblock' : 'Block', () => toggleBlock(n)));
  actions.appendChild(iconBtn('📅', 'Set deadline', () => openDatePicker(row, n)));
  actions.appendChild(iconBtn('✕', 'Delete', () => deleteNode(n), true));

  row.addEventListener('dragstart', (e) => {
    state.dragId = n.id;
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', n.id);
  });
  row.addEventListener('dragend', () => { state.dragId = null; clearDrop(); });
  row.addEventListener('dragover', (e) => dragOver(e, row, n));
  row.addEventListener('dragleave', () => clearDrop());
  row.addEventListener('drop', (e) => dropOnRow(e, row, n));
  row.addEventListener('keydown', (e) => rowKeydown(e, n));

  // Children live in a sibling block container so each row is its own flex
  // line (nested rows must stack vertically, not inline with the parent).
  if (!collapsed) {
    const children = document.createElement('div');
    children.className = 'children';
    children.addEventListener('dragover', (e) => {
      if (!state.dragId || state.dragId === n.id) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = 'move';
      clearDrop();
      row.classList.add('drop-into'); // dropping here appends into this node
    });
    children.addEventListener('dragleave', () => clearDrop());
    children.addEventListener('drop', (e) => {
      e.preventDefault();
      const id = state.dragId;
      clearDrop();
      state.dragId = null;
      if (!id || id === n.id) return;
      doMove(id, n.id, childrenOf(n.id).length);
    });
    for (const c of childrenOf(n.id)) appendRow(children, c);
    parentEl.appendChild(children);
  }
}

function iconBtn(label, title, onClick, danger) {
  const b = document.createElement('button');
  b.className = 'icon-btn' + (danger ? ' danger' : '');
  b.textContent = label;
  b.title = title;
  b.addEventListener('click', (e) => { e.stopPropagation(); onClick(); });
  return b;
}

// --- chips -------------------------------------------------------------------

function chipsFor(n, collapsed) {
  const out = [];
  if (collapsed) {
    // Collapsed parent: aggregate heat chip from the subtree.
    if (n.subtreeBlocked) out.push(['blocked', 'Blocked']);
    if (n.subtreeTier === 'high') out.push(['p1', 'P1']);
    else if (n.subtreeTier === 'boosted') {
      if (n.effectiveDeadline && n.effectiveDeadline < TODAY) out.push(['overdue', 'Overdue']);
      else if (n.effectiveDeadline) out.push(['due', 'Due ' + n.effectiveDeadline]);
    } else if (n.subtreeTier === 'low') out.push(['low', 'Low']);
    return out;
  }
  if (n.tier === 'high') out.push(['p1', 'P1']);
  if (n.effectiveDeadline) {
    if (n.effectiveDeadline < TODAY) out.push(['overdue', 'Overdue']);
    else if (n.effectiveDeadline <= CUTOFF) out.push(['due', 'Due ' + n.effectiveDeadline]);
  }
  if (n.tier === 'low') out.push(['low', 'Low']);
  if (n.blocked) out.push(['blocked', 'Blocked']);
  return out;
}

// --- mutations ---------------------------------------------------------------

function toggleCollapse(id) {
  if (state.collapsed.has(id)) state.collapsed.delete(id);
  else state.collapsed.add(id);
  localStorage.setItem('tracker.collapsed', JSON.stringify([...state.collapsed]));
  renderTree();
}

function startRename(row, n, titleEl) {
  const input = document.createElement('input');
  input.className = 'title-input';
  input.value = n.title;
  titleEl.replaceWith(input);
  input.focus();
  input.select();
  let done = false;
  const commit = async () => {
    if (done) return;
    done = true;
    if (input.value !== n.title) await api('PATCH', `/api/nodes/${n.id}`, { title: input.value });
    refresh();
  };
  const cancel = () => {
    if (done) return;
    done = true;
    refresh();
  };
  input.addEventListener('keydown', (e) => {
    e.stopPropagation();
    if (e.key === 'Enter') { e.preventDefault(); commit(); }
    else if (e.key === 'Escape') { e.preventDefault(); cancel(); }
  });
  input.addEventListener('blur', commit);
}

async function addChild(parentId) {
  const { status, data } = await api('POST', '/api/nodes', { parentId, title: '' });
  if (status === 201) {
    await refresh();
    focusNewNode(data.id);
  }
}

async function addSibling(n) {
  const { status, data } = await api('POST', '/api/nodes', { parentId: n.parentId, index: n.ord + 1, title: '' });
  if (status === 201) {
    await refresh();
    focusNewNode(data.id);
  }
}

function focusNewNode(id) {
  const row = $(`[data-id="${CSS.escape(id)}"]`);
  if (!row) return;
  const n = state.byId.get(id);
  const titleEl = row.querySelector('.title');
  if (n && titleEl) startRename(row, n, titleEl);
}

async function cyclePriority(n) {
  const next = n.priority === 'high' ? 'low' : n.priority === 'low' ? null : 'high';
  await api('PATCH', `/api/nodes/${n.id}`, { priority: next });
  refresh();
}

async function toggleBlock(n) {
  await api('PATCH', `/api/nodes/${n.id}`, { manuallyBlocked: !n.manuallyBlocked });
  refresh();
}

async function closeNode(n) {
  let { status, data } = await api('POST', `/api/nodes/${n.id}/close`, { confirm: false });
  if (status === 409 && data && data.needsConfirm) {
    if (!confirm(`Close "${n.title}" and its entire subtree?`)) return;
    ({ status, data } = await api('POST', `/api/nodes/${n.id}/close`, { confirm: true }));
  }
  if (status === 200) refresh();
}

async function deleteNode(n) {
  let { status, data } = await api('DELETE', `/api/nodes/${n.id}`);
  if (status === 409 && data && data.needsConfirm) {
    if (!confirm(`Delete "${n.title}" and its entire subtree?`)) return;
    ({ status, data } = await api('DELETE', `/api/nodes/${n.id}?confirm=true`));
  }
  if (status === 204) refresh();
}

function openDatePicker(row, n) {
  const existing = row.querySelector('.date-input');
  if (existing) {
    if (existing.showPicker) existing.showPicker();
    else existing.focus();
    return;
  }
  const input = document.createElement('input');
  input.type = 'date';
  input.className = 'date-input';
  input.value = n.deadline || '';
  let done = false;
  const commit = async () => {
    if (done) return;
    done = true;
    const v = input.value || null;
    if (v !== n.deadline) await api('PATCH', `/api/nodes/${n.id}`, { deadline: v });
    refresh();
  };
  input.addEventListener('change', commit);
  input.addEventListener('blur', commit);
  input.addEventListener('keydown', (e) => {
    e.stopPropagation();
    if (e.key === 'Escape') { e.preventDefault(); done = true; refresh(); }
  });
  const clearBtn = iconBtn('×', 'Clear deadline', async () => {
    done = true;
    await api('PATCH', `/api/nodes/${n.id}`, { deadline: null });
    refresh();
  });
  row.insertBefore(clearBtn, row.querySelector('.actions'));
  row.insertBefore(input, row.querySelector('.actions'));
  if (input.showPicker) input.showPicker();
  else input.focus();
}

function rowKeydown(e, n) {
  if (e.target !== e.currentTarget) return; // only when the row itself is focused
  if (e.key === 'Enter' && !e.ctrlKey && !e.metaKey) {
    e.preventDefault();
    addSibling(n);
  }
}

// --- drag & drop -------------------------------------------------------------

function dragOver(e, row, n) {
  if (!state.dragId || state.dragId === n.id) { clearDrop(); return; }
  e.preventDefault();
  e.dataTransfer.dropEffect = 'move';
  const rect = row.getBoundingClientRect();
  const y = e.clientY - rect.top;
  const band = y < rect.height * 0.25 ? 'before' : y > rect.height * 0.75 ? 'after' : 'into';
  clearDrop();
  row.classList.add('drop-' + band);
  row.dataset.dropBand = band;
}

function clearDrop() {
  for (const el of document.querySelectorAll('.drop-before, .drop-after, .drop-into')) {
    el.classList.remove('drop-before', 'drop-after', 'drop-into');
    delete el.dataset.dropBand;
  }
}

async function dropOnRow(e, row, n) {
  e.preventDefault();
  const id = state.dragId;
  const band = row.dataset.dropBand || 'into';
  clearDrop();
  state.dragId = null;
  if (!id || id === n.id) return;
  let parentId = n.parentId;
  let index = n.ord + (band === 'after' ? 1 : 0);
  if (band === 'into') {
    parentId = n.id;
    index = childrenOf(n.id).length;
  }
  await doMove(id, parentId, index);
}

async function doMove(id, parentId, index) {
  const { status } = await api('POST', `/api/nodes/${id}/move`, { parentId, index });
  if (status === 400) {
    const row = $(`[data-id="${CSS.escape(id)}"]`);
    if (row) {
      flash(row);
      row.classList.add('cycle-flash');
      setTimeout(() => row.classList.remove('cycle-flash'), 800);
    }
  } else if (status === 204 || status === 200) {
    refresh();
  }
}

// --- queue panel -------------------------------------------------------------

function renderQueue() {
  const el = $('#queue');
  el.textContent = '';

  const totalItems = state.queue.reduce((s, g) => s + g.items.length, 0);
  // Top-5 walk: sum group sizes in order, stop at the first sum >= 5; the
  // group that crosses the cut is fully included (spec §7 group extension).
  const shownGroups = [];
  let shownTotal = 0;
  for (const g of state.queue) {
    shownTotal += g.items.length;
    shownGroups.push(g);
    if (shownTotal >= 5) break;
  }
  const groups = state.showAllQueue ? state.queue : shownGroups;

  const frag = document.createDocumentFragment();
  for (const g of groups) {
    const group = document.createElement('div');
    group.className = 'tier-group';

    const head = document.createElement('div');
    head.className = 'tier-header';
    head.textContent = g.tier.charAt(0).toUpperCase() + g.tier.slice(1);
    group.appendChild(head);

    for (const item of g.items) {
      const it = document.createElement('div');
      it.className = 'qitem';
      const t = document.createElement('span');
      t.className = 'qtitle';
      t.textContent = item.title || 'Untitled';
      it.appendChild(t);
      if (item.deadline) {
        const cls = item.deadline < TODAY ? 'overdue' : item.deadline <= CUTOFF ? 'due' : '';
        if (cls) {
          const chip = document.createElement('span');
          chip.className = 'chip ' + cls;
          chip.textContent = item.deadline < TODAY ? 'Overdue' : item.deadline;
          it.appendChild(chip);
        }
      }
      it.addEventListener('click', () => focusRow(item.id));
      group.appendChild(it);
    }
    frag.appendChild(group);
  }
  el.appendChild(frag);

  const more = $('#queue-more');
  more.textContent = '';
  if (shownTotal < totalItems) {
    const btn = document.createElement('button');
    btn.className = 'queue-toggle';
    btn.textContent = state.showAllQueue ? 'Show less' : `Show all (${totalItems})`;
    btn.addEventListener('click', () => {
      state.showAllQueue = !state.showAllQueue;
      renderQueue();
    });
    more.appendChild(btn);
  }
}

function focusRow(id) {
  const row = $(`[data-id="${CSS.escape(id)}"]`);
  if (!row) {
    return;
  }
  row.scrollIntoView({ block: 'center', behavior: 'smooth' });
  flash(row);
}

function flash(el) {
  el.classList.remove('flash');
  void el.offsetWidth;
  el.classList.add('flash');
}

// --- global keyboard: undo/redo, Ctrl+Enter close ----------------------------

document.addEventListener('keydown', async (e) => {
  const mod = e.ctrlKey || e.metaKey;
  if (!mod) return;
  if (e.key === 'z' || e.key === 'Z') {
    e.preventDefault();
    const { status, data } = await api('POST', e.shiftKey ? '/api/redo' : '/api/undo');
    if (status === 200 && data && data.changed) refresh();
  } else if (e.key === 'y' || e.key === 'Y') {
    e.preventDefault();
    const { status, data } = await api('POST', '/api/redo');
    if (status === 200 && data && data.changed) refresh();
  } else if (e.key === 'Enter') {
    // Ctrl+Enter on a tree row closes it.
    const row = e.target.closest ? e.target.closest('.row') : null;
    if (row) {
      const n = state.byId.get(row.dataset.id);
      if (n) {
        e.preventDefault();
        closeNode(n);
      }
    }
  }
});

// --- root-level drop: append as a root ---------------------------------------

$('#tree').addEventListener('dragover', (e) => {
  if (!state.dragId) return;
  e.preventDefault();
});

$('#tree').addEventListener('drop', async (e) => {
  if (e.target !== $('#tree')) return; // rows handle their own drops
  e.preventDefault();
  const id = state.dragId;
  state.dragId = null;
  if (!id) return;
  await doMove(id, null, childrenOf(null).length);
});

$('#add-root').addEventListener('click', () => addChild(null));

refresh();
