(() => {
  const all = (s, r = document) => [...r.querySelectorAll(s)];
  // fields that belong to one way of signing in or one rhythm
  for (const [id, key] of [['auth', 'auth'], ['every', 'every']]) {
    const pick = document.getElementById(id); if (!pick) continue;
    const show = () => all(`[data-${key}]`).forEach(e => e.hidden = !e.dataset[key].split(' ').includes(pick.value));
    pick.addEventListener('change', show); show();
  }
  const line = document.getElementById('line'), box = document.getElementById('hints'); if (!line) return;
  let words = null, items = [], at = -1, turn = 0; const looked = {};
  const load = async () => words ??= await fetch('/app/words').then(r => r.ok ? r.json() : []).catch(() => []);
  // the piece of the line around the cursor, with quotes kept together
  const piece = () => {
    const pos = line.selectionStart, left = line.value.slice(0, pos); let start = 0, quote = false;
    for (let i = 0; i < left.length; i++) { if (left[i] === '"' && left[i - 1] !== '\\') quote = !quote; else if (left[i] === ' ' && !quote) start = i + 1; }
    return { start, pos, text: left.slice(start) };
  };
  const quote = v => /[\s"“„\\=]/.test(v) ? '"' + v.replace(/(["\\])/g, '\\$1') + '"' : v;
  const fold = s => s.toLocaleLowerCase();
  const find = async () => {
    const p = piece(), list = await load();
    if (p.start === 0) { const q = fold(p.text.replace(/^\//, '')); return list.filter(w => !q || w.word.startsWith(q) || w.word.includes(q) || fold(w.title).includes(q)).sort((a, b) => b.word.startsWith(q) - a.word.startsWith(q) || (q ? a.word.length - b.word.length : 0)).slice(0, 12).map(w => ({ show: '/' + w.word, note: w.title, put: '/' + w.word + ' ' })); }
    const w = list.find(x => x.word === (line.value.match(/^\/?(\S+)/)?.[1] ?? '').toLowerCase()); if (!w) return [];
    const eq = p.text.indexOf('=');
    if (eq < 0) { const rest = line.value.slice(0, p.start) + line.value.slice(p.pos); return w.fields.filter(f => f.name.startsWith(p.text.toLowerCase()) && !new RegExp('\\s' + f.name + '=').test(rest)).map(f => ({ show: f.name + '=', note: f.label + (f.required ? ', required' : ''), put: f.name + '=' })); }
    const f = w.fields.find(x => x.name === p.text.slice(0, eq)); if (!f) return [];
    let cs = f.choices ?? [];
    if (f.looked_up) { const key = w.word + '/' + f.name; cs = (looked[key] ??= await fetch('/app/words/' + key).then(r => r.json()).catch(() => ({ choices: [] }))).choices; setTimeout(() => delete looked[key], 60000); }
    const q = fold(p.text.slice(eq + 1).replace(/^"|"$/g, ''));
    return cs.filter(c => !q || fold(c.label).includes(q) || fold(c.value).includes(q)).slice(0, 12).map(c => ({ show: c.label, note: c.value === c.label ? '' : c.value, put: f.name + '=' + quote(c.value) + ' ' }));
  };
  const mark = n => { at = n; all('li', box).forEach((li, i) => { li.setAttribute('aria-selected', i === at); if (i === at) { li.scrollIntoView({ block: 'nearest' }); line.setAttribute('aria-activedescendant', li.id); } }); if (at < 0) line.removeAttribute('aria-activedescendant'); };
  const close = () => { box.hidden = true; items = []; mark(-1); line.setAttribute('aria-expanded', 'false'); };
  const take = i => { const p = piece(), it = items[i]; line.setRangeText(it.put, p.start, p.pos, 'end'); line.focus(); draw(); };
  const draw = async () => {
    const mine = ++turn, found = await find(); if (mine !== turn || document.activeElement !== line) return;
    items = found; box.replaceChildren(...found.map((it, i) => { const li = document.createElement('li'), b = document.createElement('b'), s = document.createElement('span'); li.id = 'hint' + i; li.setAttribute('role', 'option'); b.textContent = it.show; s.textContent = it.note; li.append(b, s); li.onmousedown = e => { e.preventDefault(); take(i); }; return li; }));
    box.hidden = !found.length; line.setAttribute('aria-expanded', String(!!found.length)); mark(-1);
  };
  line.addEventListener('input', draw); line.addEventListener('click', draw); line.addEventListener('blur', close);
  line.addEventListener('keydown', e => {
    if (e.isComposing) return;
    if (e.key === 'ArrowDown' && !box.hidden) { e.preventDefault(); mark((at + 1) % items.length); }
    else if (e.key === 'ArrowUp' && !box.hidden) { e.preventDefault(); mark(at <= 0 ? items.length - 1 : at - 1); }
    else if (e.key === 'Tab' && !e.shiftKey && !box.hidden && items.length) { e.preventDefault(); take(Math.max(at, 0)); }
    else if (e.key === 'Enter' && at >= 0) { e.preventDefault(); take(at); }
    else if (e.key === 'Escape' && !box.hidden) { e.preventDefault(); close(); }
  });
})();
