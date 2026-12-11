'use strict';
// Paid packs: Doppel (duplicate finder) and Space Inspector. Plain DOM like
// app.js, which loads first and supplies h, fill, $, api, bytes, toast, S.
// A locked pack shows what it does and a link to get it; the daemon is the
// real gate (HTTP 402), this file only decides what to draw.

// The optional-support note every paid surface carries, in the nine languages
// the Apple apps ship. Wording follows the portfolio's standard note.
const SUPPORT_NOTE = {
  en: 'Packs are completely optional. Enter Space is one of more than 24 apps maintained by one person in his spare time, and he doesn’t earn enough to live on. Your support funds new features and the fixes each new device and software update requires. If you find Enter Space useful, it is appreciated, and the free app stays free either way.',
  de: 'Packs sind völlig optional. Enter Space ist eine von mehr als 24 Apps, die eine einzelne Person in ihrer Freizeit pflegt – und davon kann er nicht leben. Deine Unterstützung finanziert neue Funktionen und die Anpassungen, die jedes neue Gerät und jedes Software-Update erfordert. Wenn dir Enter Space nützt, freut er sich darüber; die kostenlose App bleibt in jedem Fall kostenlos.',
  es: 'Los packs son totalmente opcionales. Enter Space es una de más de 24 apps que mantiene una sola persona en su tiempo libre, y no gana lo suficiente para vivir de ello. Tu apoyo financia nuevas funciones y las correcciones que exige cada nuevo dispositivo y actualización de software. Si Enter Space te resulta útil, se agradece, y la app gratuita seguirá siendo gratuita en cualquier caso.',
  fr: 'Les packs sont entièrement facultatifs. Enter Space fait partie de plus de 24 apps entretenues par une seule personne sur son temps libre, qui ne gagne pas assez pour en vivre. Votre soutien finance de nouvelles fonctionnalités et les correctifs que chaque nouvel appareil et chaque mise à jour logicielle exigent. Si Enter Space vous est utile, c’est apprécié, et l’app gratuite reste gratuite dans tous les cas.',
  it: 'I pack sono del tutto facoltativi. Enter Space è una delle oltre 24 app mantenute da una sola persona nel tempo libero, che non guadagna abbastanza per vivere. Il tuo sostegno finanzia nuove funzioni e gli interventi che ogni nuovo dispositivo e aggiornamento software richiede. Se Enter Space ti è utile, è apprezzato, e l’app gratuita resta gratuita in ogni caso.',
  ja: 'パックはあくまで任意です。Enter Space は、たった一人が空き時間に保守している 24 以上のアプリのひとつで、それだけでは生活できるほどの収入にはなっていません。いただいた支援は、新機能と、新しいデバイスやソフトウェアのアップデートごとに必要になる修正に使われます。Enter Space をお役に立てていただけたなら幸いです。無料版はどちらの場合も無料のままです。',
  ko: '팩은 전적으로 선택 사항입니다. Enter Space는 한 사람이 여가 시간에 관리하는 24개 이상의 앱 중 하나이며, 생계를 유지할 만큼의 수입은 되지 않습니다. 여러분의 후원은 새로운 기능과, 새 기기와 소프트웨어 업데이트마다 필요한 수정에 쓰입니다. Enter Space가 유용하셨다면 감사한 일이며, 무료 앱은 어느 쪽이든 계속 무료입니다.',
  'pt-BR': 'Os packs são totalmente opcionais. O Enter Space é um de mais de 24 apps mantidos por uma só pessoa no tempo livre, que não ganha o suficiente para viver disso. Seu apoio financia novos recursos e as correções que cada novo dispositivo e atualização de software exigem. Se o Enter Space é útil para você, isso é apreciado, e o app gratuito continua gratuito de qualquer forma.',
  'zh-Hans': '扩展包完全是可选的。Enter Space 是一个人利用业余时间维护的 24 多款应用之一，收入并不足以维持生活。你的支持将用于开发新功能，以及适配每一款新设备和每一次软件更新所需的修复。如果你觉得 Enter Space 有用，我们由衷感谢；无论如何，免费版都会一直免费。',
};

function supportNoteText(lang) {
  const l = (lang || (navigator.language || 'en')).toLowerCase();
  if (l.startsWith('pt')) return SUPPORT_NOTE['pt-BR'];
  if (l.startsWith('zh')) return SUPPORT_NOTE['zh-Hans'];
  return SUPPORT_NOTE[l.slice(0, 2)] || SUPPORT_NOTE.en;
}
function supportNote() { return h('p', { class: 'hint support-note', lang: (navigator.language || 'en') }, supportNoteText()); }

// What each pack is, for the locked view. Titles and blurbs come from the daemon's
// catalog so they cannot drift from what the Settings card shows.
async function lockedView(feature, buyUrl) {
  let info = { title: feature, blurb: '' };
  try {
    const L = await api('GET', '/api/license');
    info = (L.catalog || []).find((c) => c.feature === feature) || info;
    buyUrl = buyUrl || L.buyUrl;
  } catch { /* the card still works without the blurb */ }
  return h('div', { class: 'card locked' },
    h('h2', {}, info.title + ' pack'),
    h('p', {}, info.blurb),
    h('div', { class: 'row' },
      h('a', { class: 'button primary', href: buyUrl, target: '_blank', rel: 'noopener' }, 'Get the ' + info.title + ' pack'),
      h('button', { onclick: () => showTab('settings') }, 'I have a key')),
    supportNote());
}

// A remote and folder to look at. Returns the elements and a getter.
function targetPicker() {
  const remotes = (S && S.config && S.config.remotes) || [];
  const sel = h('select', { 'aria-label': 'Storage' }, remotes.map((r) => h('option', { value: r.name + ':' }, `${r.name} (${r.type})`)));
  const path = h('input', { placeholder: 'Whole storage, or a folder such as Photos/2024', spellcheck: 'false' });
  // pathPicker writes "remote:folder" into its target when a folder is chosen;
  // keep only the folder in the box (the remote has its own dropdown).
  const picker = pathPicker(path, () => sel.value);
  const strip = () => { if (path.value.startsWith(sel.value)) path.value = path.value.slice(sel.value.length); };
  new MutationObserver(strip).observe(picker.box, { attributes: true, attributeFilter: ['class'] });
  return {
    nodes: h('div', { class: 'row target' }, sel, path, picker.btn),
    box: picker.box,
    get: () => { strip(); return { fs: sel.value, path: path.value.trim().replace(/^\/+|\/+$/g, '') }; },
    empty: !remotes.length,
  };
}

// Run fn against a pack route; a 402 swaps the whole tab for the locked view.
async function packCall(section, method, url, body) {
  try { return await api(method, url, body); }
  catch (e) {
    if (e.status === 402) { fill(section, await lockedView(e.data && e.data.feature, e.data && e.data.buyUrl)); return null; }
    throw e;
  }
}

function pct(n) { return (n >= 10 ? Math.round(n) : Math.round(n * 10) / 10) + '%'; }

// =====================================================================
// Space Inspector
// =====================================================================
const insp = { poll: null, cwd: '', sel: new Set(), kinds: new Map() };

async function inspectorOpen() {
  const sec = $('inspector');
  const tp = targetPicker();
  const body = h('div', { id: 'inspector-body' });
  const go = h('button', { class: 'primary', onclick: () => inspectorStart(sec, tp, body) }, 'Scan');
  fill(sec,
    h('div', { class: 'head' }, h('h1', {}, 'Space Inspector')),
    h('p', { class: 'lede' }, 'See what is using space in any storage, folder by folder. Nothing is downloaded: it only reads the listings.'),
    tp.empty ? h('p', { class: 'hint' }, 'Add a remote first (Remotes tab).') : [tp.nodes, tp.box, h('div', { class: 'row' }, go)],
    body, supportNote());
  const st = await packCall(sec, 'GET', '/api/inspector/state');
  if (st && (st.running || st.done)) { insp.cwd = ''; inspectorTick(body); }
}

async function inspectorStart(sec, tp, body) {
  const t = tp.get();
  insp.cwd = ''; insp.sel.clear();
  const r = await packCall(sec, 'POST', '/api/inspector/scan', t).catch((e) => { toast(e.message, true); return null; });
  if (r) inspectorTick(body);
}

async function inspectorTick(body) {
  clearTimeout(insp.poll);
  let st, lv;
  try {
    st = await api('GET', '/api/inspector/state');
    lv = await api('GET', '/api/inspector/level?path=' + encodeURIComponent(insp.cwd));
  } catch (e) { fill(body, h('p', { class: 'error' }, e.message)); return; }
  renderInspector(body, st, lv);
  if (st.running && $('inspector').classList.contains('on')) insp.poll = setTimeout(() => inspectorTick(body), 1000);
}

function renderInspector(body, st, lv) {
  const crumbs = [h('button', { class: 'link', onclick: () => { insp.cwd = ''; inspectorTick(body); } }, st.fs + st.path)];
  const root = st.path;
  const rel = lv.path === root ? '' : lv.path.slice(root ? root.length + 1 : 0);
  let acc = root;
  for (const part of rel ? rel.split('/') : []) {
    acc = acc ? acc + '/' + part : part;
    const to = acc;
    crumbs.push(' / ', h('button', { class: 'link', onclick: () => { insp.cwd = to; inspectorTick(body); } }, part));
  }
  const rows = lv.rows.map((r) => {
    const key = r.path + (r.isDir ? '/' : '');
    const deletable = r.name !== '';
    insp.kinds.set(key, r.isDir);
    return h('div', { class: 'space-row' },
      deletable ? h('input', { type: 'checkbox', 'aria-label': 'Select ' + r.name, checked: insp.sel.has(key), onchange: (e) => { e.target.checked ? insp.sel.add(key) : insp.sel.delete(key); inspectorTick(body); } }) : h('span'),
      h('div', { class: 'space-name' },
        r.isDir ? h('button', { class: 'link', onclick: () => { insp.cwd = r.path; inspectorTick(body); } }, '📁 ' + r.name)
          : h('span', {}, r.name ? '📄 ' + r.name : `${r.files.toLocaleString()} smaller files here`),
        h('div', { class: 'bar' }, h('i', { style: `width:${Math.max(r.percent, 0.5)}%` }))),
      h('div', { class: 'space-size' }, bytes(r.bytes), h('span', { class: 'hint' }, pct(r.percent) + (r.isDir && !r.ready ? ' · scanning…' : ''))));
  });
  const picked = [...insp.sel];
  fill(body,
    h('div', { class: 'card' },
      h('div', { class: 'row spread' }, h('div', {}, crumbs),
        h('div', { class: 'row' },
          st.running ? h('button', { onclick: async () => { await api('POST', '/api/inspector/stop'); inspectorTick(body); } }, 'Stop') : null,
          h('button', { class: 'danger', disabled: !picked.length, onclick: () => inspectorDelete(body, picked) }, picked.length ? `Delete ${picked.length}…` : 'Delete…'))),
      h('p', { class: 'hint' }, `${bytes(lv.bytes)} in ${lv.files.toLocaleString()} files` + (st.running ? ` · scanning ${st.current || ''}` : st.error ? ' · ' + st.error : '') + (st.skipped ? ` · ${st.skipped} folders could not be read` : '')),
      rows.length ? rows : h('p', { class: 'hint' }, st.running ? 'Looking…' : 'Nothing here.'),
      lv.more ? h('p', { class: 'hint' }, `${lv.more} smaller items not shown`) : null));
}

function inspectorDelete(body, picked) {
  const items = picked.map((k) => ({ path: k.replace(/\/$/, ''), isDir: k.endsWith('/') }));
  const { err } = openDialog('Delete from storage?', [
    h('p', {}, `${items.length} ${items.length === 1 ? 'item' : 'items'} will be deleted from the storage itself, not just from this list.`),
    h('p', { class: 'hint' }, 'Storage with a trash or recycle bin (Google Drive, OneDrive, …) keeps them there. Others delete for good.'),
    h('ul', {}, items.slice(0, 8).map((i) => h('li', {}, i.path)), items.length > 8 ? h('li', {}, `and ${items.length - 8} more`) : null)],
  [h('button', { type: 'button', onclick: () => closeDialog() }, 'Cancel'),
    h('button', { type: 'button', class: 'danger', onclick: async () => {
      try { const r = await api('POST', '/api/inspector/delete', { items }); insp.sel.clear(); closeDialog(); toast(`Freed ${bytes(r.freed)}`); inspectorTick(body); }
      catch (e) { err.textContent = e.message; }
    } }, 'Delete')]);
}

// =====================================================================
// Doppel
// =====================================================================
const dop = { poll: null, keep: 'oldest', sel: new Set() };

async function doppelOpen() {
  const sec = $('doppel');
  const tp = targetPicker();
  const visual = h('input', { type: 'checkbox' });
  const body = h('div', { id: 'doppel-body' });
  const go = h('button', { class: 'primary', onclick: async () => {
    dop.sel.clear();
    const r = await packCall(sec, 'POST', '/api/doppel/scan', { ...tp.get(), visual: visual.checked }).catch((e) => { toast(e.message, true); return null; });
    if (r) doppelTick(body);
  } }, 'Find duplicates');
  fill(sec,
    h('div', { class: 'head' }, h('h1', {}, 'Doppel')),
    h('p', { class: 'lede' }, 'Find duplicate files, exact and look-alike, and clean them up safely. Exact matches use the storage’s own fingerprints where it has them; nothing is deleted until you choose, and one copy of everything always stays.'),
    tp.empty ? h('p', { class: 'hint' }, 'Add a remote first (Remotes tab).') : [tp.nodes, tp.box,
      h('label', { class: 'check' }, visual, 'Also find look-alike pictures ', h('span', { class: 'hint' }, 'resized or re-saved copies; downloads each picture once to compare it')),
      h('div', { class: 'row' }, go)],
    body, supportNote());
  const st = await packCall(sec, 'GET', '/api/doppel/state');
  if (st && (st.running || st.done)) doppelTick(body);
}

async function doppelTick(body) {
  clearTimeout(dop.poll);
  let r;
  try { r = await api('GET', '/api/doppel/groups?keep=' + encodeURIComponent(dop.keep)); }
  catch (e) { fill(body, h('p', { class: 'error' }, e.message)); return; }
  renderDoppel(body, r.state, r.groups);
  if (r.state.running && $('doppel').classList.contains('on')) dop.poll = setTimeout(() => doppelTick(body), 1000);
}

const PHASES = { listing: 'Listing files', hashing: 'Comparing fingerprints', looking: 'Looking at pictures', done: 'Done' };

function renderDoppel(body, st, groups) {
  const keepSel = h('select', { 'aria-label': 'Keep', onchange: (e) => { dop.keep = e.target.value; dop.sel.clear(); doppelTick(body); } },
    [['oldest', 'Keep the oldest'], ['newest', 'Keep the newest'], ['largest', 'Keep the largest'], ['shortest', 'Keep the shortest name']].map(([v, t]) => h('option', { value: v, selected: v === dop.keep }, t)));
  const suggested = () => groups.flatMap((g) => g.files.filter((f) => !f.keep).map((f) => f.path));
  const picked = [...dop.sel];
  const status = st.running ? `${PHASES[st.phase] || st.phase}… ${st.files.toLocaleString()} files${st.current ? ' · ' + st.current : ''}`
    : st.error ? st.error
    : st.done ? (groups.length ? `${groups.length} groups, ${bytes(groups.reduce((a, g) => a + g.wasted, 0))} could be freed` : 'No duplicates found.') : '';
  fill(body,
    h('div', { class: 'card' },
      h('div', { class: 'row spread' }, h('span', { class: 'hint' }, status + (st.skipped ? ` · ${st.skipped} items skipped` : '')),
        h('div', { class: 'row' },
          st.running ? h('button', { onclick: async () => { await api('POST', '/api/doppel/stop'); doppelTick(body); } }, 'Stop') : null,
          groups.length ? [keepSel,
            h('button', { onclick: () => { dop.sel = new Set(suggested()); doppelTick(body); } }, 'Select the extras'),
            h('button', { class: 'danger', disabled: !picked.length, onclick: () => doppelDelete(body, picked) }, picked.length ? `Delete ${picked.length}…` : 'Delete…')] : null))),
    ...groups.slice(0, 200).map((g) => h('div', { class: 'card group' },
      h('div', { class: 'row spread' }, h('b', {}, g.kind === 'exact' ? 'Exact copies' : 'Look-alikes'), h('span', { class: 'hint' }, `${g.files.length} files · ${bytes(g.wasted)} to free`)),
      ...g.files.map((f) => h('label', { class: 'check dop-file' },
        h('input', { type: 'checkbox', checked: dop.sel.has(f.path), onchange: (e) => { e.target.checked ? dop.sel.add(f.path) : dop.sel.delete(f.path); doppelTick(body); } }),
        h('span', {}, f.path, f.keep ? h('span', { class: 'saved' }, ' keep') : null),
        h('span', { class: 'hint' }, `${bytes(f.size)} · ${(f.modTime || '').slice(0, 10)}`))))),
    groups.length > 200 ? h('p', { class: 'hint' }, `${groups.length - 200} more groups; clean these up and scan again.`) : null);
}

function doppelDelete(body, paths) {
  const { err } = openDialog('Delete these copies?', [
    h('p', {}, `${paths.length} ${paths.length === 1 ? 'file' : 'files'} will be deleted from the storage itself. At least one copy in every group stays.`),
    h('p', { class: 'hint' }, 'Storage with a trash or recycle bin keeps them there. Others delete for good.')],
  [h('button', { type: 'button', onclick: () => closeDialog() }, 'Cancel'),
    h('button', { type: 'button', class: 'danger', onclick: async () => {
      try { const r = await api('POST', '/api/doppel/delete', { paths }); dop.sel.clear(); closeDialog(); toast(`Freed ${bytes(r.freed)}`); doppelTick(body); }
      catch (e) { err.textContent = e.message; }
    } }, 'Delete')]);
}

// ---------- wire into the tabs ----------
document.addEventListener('esl-tab', (e) => {
  if (e.detail === 'doppel') doppelOpen();
  if (e.detail === 'inspector') inspectorOpen();
});
