'use strict';
const $ = id => document.getElementById(id);
const titles = { today:'今日壁纸', gallery:'我的图库', history:'轮播记录', settings:'轮播设置' };
const perPage = 16;
let data, state, files, current, fileIDs, page = 1, timer, toastTimer, busy = false;
const imageURL = id => '/api/file/' + id;
function message(text) {
  $('toast').textContent = text;
  $('toast').hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $('toast').hidden = true, 3800);
}
function signIn() {
  clearTimeout(timer);
  $('removeDialog').close();
  $('viewer').close();
  data = state = current = null;
  files = [];
  $('app').hidden = true;
  $('signin').hidden = false;
  $('password').focus();
}
async function request(url, body) {
  const options = body === undefined ? {} : {
    method:'POST', headers:{'X-Wallpaper':'1'}, body:body instanceof File ? body : JSON.stringify(body)
  };
  const response = await fetch(url, options);
  const result = await response.json().catch(() => ({}));
  if (!response.ok) {
    if (response.status === 401) signIn();
    if (response.status === 409 && data) await load(true);
    throw new Error(result.error || '请求失败，状态码 ' + response.status);
  }
  return result;
}
async function act(fn) {
  if (busy) return;
  busy = true;
  try { await fn(); }
  catch (error) { message(error.message); }
  finally { busy = false; }
}
function clock(value, includeYear = false) {
  return new Intl.DateTimeFormat('zh-CN', {
    timeZone:data.zone, year:includeYear ? 'numeric' : undefined, month:'2-digit', day:'2-digit',
    hour:'2-digit', minute:'2-digit', hourCycle:'h23'
  }).format(new Date(value));
}
async function load(force = false) {
  const result = await request('/api/manage' + (force ? '?refresh=1' : ''));
  data = result;
  state = data.state;
  files = data.files || [];
  fileIDs = new Set(files.map(f => f.id));
  current = files.find(f => f.id === state.current);
  $('signin').hidden = true;
  $('app').hidden = false;
  $('date').textContent = new Date(data.now).toLocaleDateString('zh-CN', {
    timeZone:data.zone,month:'long',day:'numeric',weekday:'long'
  });
  render();
  clearTimeout(timer);
  const delay = new Date(state.next) - new Date(data.now);
  timer = setTimeout(refreshDue, Math.min(86400000, Math.max(500, delay + 300)));
}
function refreshDue() {
  if (!data) return;
  timer = setTimeout(refreshDue, 30000);
  if (!document.hidden) act(() => load());
}
function render() {
  if (!data) return;
  const hash = location.hash.slice(1);
  const view = Object.hasOwn(titles,hash) ? hash : 'today';
  for (const id of Object.keys(titles)) $(id).hidden = id !== view;
  for (const link of document.querySelectorAll('nav a')) link.toggleAttribute('aria-current',link.hash === '#' + view);
  $('title').textContent = titles[view];
  if (view === 'today') today();
  if (view === 'gallery') gallery();
  if (view === 'history') historyList();
  if (view === 'settings') {
    $('timezone').textContent = '服务端时区 ' + data.zone + ' · 手动换图不改变切换时间';
    $('at').value = state.at;
    $('days').value = state.days;
  }
}
function today() {
  const active = files.filter(f => !state.excluded[f.id]);
  const seen = active.filter(f => state.seen[f.id]).length;
  $('stage').hidden = $('downloadLink').hidden = !current;
  $('empty').hidden = !!current;
  $('advance').disabled = !current || active.length < 2;
  $('copy').disabled = !current;
  $('round').textContent = '第 ' + state.round + ' 轮';
  $('seen').textContent = seen;
  $('total').textContent = '/ ' + active.length + ' 张';
  $('meter').max = Math.max(1, active.length);
  $('meter').value = seen;
  $('left').textContent = !active.length ? '暂无参与轮播的原图' : active.length === 1 ?
    '只有一张可用原图' : active.length === seen ? '本轮已结束，下次将开始新一轮' :
    '本轮还剩 ' + (active.length - seen) + ' 张未展示';
  $('nextTime').textContent = clock(state.next);
  $('filename').textContent = current?.name || '';
  $('nextTime').title = data.zone;
  previousCard();
  if (!current) { $('dimensions').textContent = ''; $('hero').removeAttribute('src'); return; }
  const url = imageURL(current.id);
  $('downloadLink').href = url + '?download=1';
  if ($('hero').getAttribute('src') !== url) {
    $('dimensions').textContent = '正在读取原图…';
    $('hero').src = url;
  }
}
function previousCard() {
  // History is newest first. Never substitute an older file if the last one is gone.
  const lastID = state.history?.[1]?.picture.id;
  const previous = current && lastID && lastID !== current.id && files.find(f => f.id === lastID);
  $('previous').hidden = !previous;
  if (!previous) return;
  const removed = !!state.excluded[previous.id];
  $('previewPrevious').hidden = $('removePrevious').hidden = removed;
  $('removedNote').hidden = $('undoPrevious').hidden = !removed;
  $('previousName').textContent = previous.name;
  $('previewPrevious').title = previous.name;
  $('previewPrevious').onclick = () => preview(previous);
  $('removePrevious').onclick = () => askRemove(previous,'移除上一张壁纸？');
  $('undoPrevious').onclick = () => change('restore',{id:previous.id});
}
function askRemove(f, title = '从图库中移除这张壁纸？') {
  const revision = state.revision;
  const dialog = $('removeDialog');
  $('removeTitle').textContent = title;
  $('removeName').textContent = (f.uploaded ? '后台上传 / ' : '只读目录 / ') + f.name;
  let effect = '当前壁纸不变。';
  if (current?.id === f.id) {
    effect = files.some(other => other.id !== f.id && !state.excluded[other.id])
      ? '当前壁纸会立即更换。' : '这是最后一张可用壁纸，移除后 NAS 将暂时无法取图。';
  }
  $('removeEffect').textContent = effect + '以后每轮都会跳过这张图。';
  $('toast').hidden = true;
  $('confirmRemove').onclick = () => {
    if (busy) return;
    dialog.close();
    // Use the revision the user reviewed, even if another tab or midnight changed the wallpaper.
    change('exclude',{id:f.id},revision);
  };
  dialog.showModal();
}
$('cancelRemove').onclick = () => $('removeDialog').close();
$('hero').onload = () => {
  const img = $('hero');
  $('dimensions').textContent = img.naturalWidth + ' × ' + img.naturalHeight + '  ·  原图';
};
$('hero').onerror = () => $('dimensions').textContent = '无法显示原图，请检查文件后刷新目录';
function node(tag, cls, value) {
  const el = document.createElement(tag);
  el.className = cls;
  if (value !== undefined) el.textContent = value;
  return el;
}
function canSelect(f) {
  return fileIDs.has(f.id) && !state.excluded[f.id] && f.id !== state.current;
}
function preview(f, list = [f]) {
  const dialog = $('viewer');
  const revision = state.revision;
  const select = $('usePreview');
  let index = list.indexOf(f);
  function show() {
    const item = list[index];
    const img = $('full');
    $('fullName').textContent = item.name;
    $('fullName').title = item.name;
    $('browse').hidden = list.length === 1;
    $('position').textContent = (index + 1) + ' / ' + list.length;
    $('previewBack').disabled = index === 0;
    $('previewForward').disabled = index === list.length - 1;
    select.hidden = !canSelect(item);
    select.disabled = true;
    select.onclick = () => {
      if (busy) return;
      dialog.close();
      change('select',{id:item.id},revision);
    };
    let info = state.seen[item.id] ? '再次选用不改变本轮进度' : '本轮未展示';
    if (item.id === state.current) info = '当前壁纸';
    if (state.excluded[item.id]) info = '已移除，恢复后才可选用';
    $('previewInfo').textContent = info;
    img.hidden = true;
    $('previewMessage').textContent = '正在读取原图…';
    img.onload = () => {
      img.hidden = false;
      $('previewMessage').textContent = '';
      select.disabled = false;
    };
    img.onerror = () => { $('previewMessage').textContent = '无法显示原图，请刷新目录后重试'; };
    img.src = imageURL(item.id);
  }
  $('previewBack').onclick = () => { index--; show(); };
  $('previewForward').onclick = () => { index++; show(); };
  show();
  dialog.showModal();
}
function details(f, subtitle, list) {
  const group = node('div','details');
  const name = node('button','name',f.name);
  name.title = f.name;
  name.disabled = !fileIDs.has(f.id);
  name.onclick = () => preview(f,list);
  group.append(name,node('small','',subtitle));
  return group;
}
function gallery() {
  const query = $('search').value.toLowerCase().trim();
  const filter = $('filter').value;
  const found = files.filter(f => {
    if (!f.name.toLowerCase().includes(query)) return false;
    if (filter === 'out') return state.excluded[f.id];
    if (state.excluded[f.id]) return false;
    if (filter === 'seen') return state.seen[f.id];
    if (filter === 'fresh') return !state.seen[f.id];
    return filter !== 'uploaded' || f.uploaded;
  });
  const pages = Math.max(1, Math.ceil(found.length/perPage));
  page = Math.min(page,pages);
  $('page').textContent = page + ' / ' + pages;
  $('prev').disabled = page === 1;
  $('more').disabled = page === pages;
  $('galleryCount').textContent = '共 ' + found.length + ' 张 · 点击文件名预览原图';
  $('items').replaceChildren();
  for (const f of found.slice((page-1)*perPage,page*perPage)) {
    const row = node('div','row');
    const out = state.excluded[f.id];
    const seen = state.seen[f.id];
    const status = out ? '已移除' : state.current === f.id ? '当前' : seen ? '已展示' : '未展示';
    const actions = node('div','actions');
    if (canSelect(f)) actions.append(selectButton(f));
    actions.append(out ? actionButton('恢复',() => change('restore',{id:f.id})) : removeButton(f));
    if (f.uploaded) actions.append(actionButton('移至回收站',() => {
      if (confirm('将这张上传的原图移到数据卷回收站？')) change('trash',{id:f.id});
    }));
    row.append(details(f,f.uploaded?'后台上传':'只读目录',found),node('span','pill',status),actions);
    $('items').append(row);
  }
}
function actionButton(label, onClick, cls = '') {
  const button = node('button',cls,label);
  button.onclick = onClick;
  return button;
}
function removeButton(f) {
  return actionButton('移除',() => askRemove(f),'danger');
}
function selectButton(f) {
  return actionButton('设为今日',() => change('select',{id:f.id}),'select');
}
function historyList() {
  const query = $('historySearch').value.trim().toLowerCase();
  const matches = (state.history || []).map((entry, index) => ({
    ...entry, latest:index === 0, stamp:clock(entry.when,true).replaceAll('/','-')
  })).filter(entry => entry.picture.name.toLowerCase().includes(query) ||
    entry.stamp.includes(query.replaceAll('/','-')));
  const available = matches.map(entry => entry.picture).filter(f => fileIDs.has(f.id) && !state.excluded[f.id]);
  $('historyCount').textContent = matches.length
    ? (query ? '找到 ' + matches.length + ' 条记录' : '最近 ' + matches.length + ' 次切换') + ' · 点击文件名可逐张预览'
    : query ? '没有匹配的记录，可在图库中查找更早的壁纸。' : '还没有轮播记录。';
  $('records').replaceChildren();
  for (const entry of matches) {
    const row = node('div','row');
    const f = entry.picture;
    row.append(details(f,entry.stamp,state.excluded[f.id] ? [f] : available),node('span','pill',entry.reason));
    if (!fileIDs.has(f.id)) row.append(node('small','','文件已移走'));
    else if (state.excluded[f.id]) row.append(node('small','','已移除'));
    else if (entry.latest && f.id === state.current) row.append(node('small','','当前壁纸'));
    else if (canSelect(f)) {
      const actions = node('div','actions');
      actions.append(selectButton(f),removeButton(f));
      row.append(actions);
    }
    $('records').append(row);
  }
}
function change(action,payload={},revision=state.revision) {
  act(async () => {
    await request(action === 'next' ? '/api/daily/next' : '/api/manage/'+action, {...payload,revision});
    await load();
    if (action === 'select') {
      location.hash = 'today';
      window.scrollTo(0,0);
    }
    message(({schedule:'切换时间已保存',reset:'已开始新一轮',next:'今日壁纸已更换',select:'已设为今日壁纸',
      exclude:'已移除，以后不再轮播',restore:'已恢复到图库'})[action] || '图库已更新');
  });
}
async function copy(path) {
  const url = new URL(path,location.origin);
  url.searchParams.set('key',data.key);
  try { await navigator.clipboard.writeText(url.href); message('已复制每日原图链接，请妥善保管'); }
  catch { $('address').value = url.href; $('manual').showModal(); $('address').select(); }
}
$('manual').onclose = () => $('address').value = '';
$('done').onclick = () => $('manual').close();
$('viewer').onkeydown = e => {
  if (e.key === 'ArrowLeft') $('previewBack').click();
  if (e.key === 'ArrowRight') $('previewForward').click();
};
$('viewer').onclose = () => {
  $('full').onload = $('full').onerror = null;
  $('full').removeAttribute('src');
  $('previewBack').onclick = $('previewForward').onclick = $('usePreview').onclick = null;
};
$('close').onclick = () => $('viewer').close();
$('stage').onclick = () => preview(current);
$('copy').onclick = () => copy('/api/daily/image');
$('legacy').onclick = () => copy('/index.php');
$('advance').onclick = () => change('next');
$('reset').onclick = () => { if (confirm('提前结束本轮？除当前图片外，已展示的图片将重新参与轮播。')) change('reset'); };
$('schedule').onsubmit = e => {
  e.preventDefault();
  change('schedule',{at:$('at').value,days:Number($('days').value)});
};
$('search').oninput = $('filter').onchange = () => { page = 1; gallery(); };
$('historySearch').oninput = historyList;
$('browseSeen').onclick = () => {
  page = 1;
  $('search').value = '';
  $('filter').value = 'seen';
  location.hash = 'gallery';
};
$('prev').onclick = () => { page--; gallery(); window.scrollTo(0,0); };
$('more').onclick = () => { page++; gallery(); window.scrollTo(0,0); };
$('refresh').onclick = () => act(async () => { await load(true); message('目录已刷新'); });
$('upload').onclick = () => $('picker').click();
$('picker').onchange = () => act(async () => {
  const batch = Array.from($('picker').files);
  $('picker').value = '';
  let count = 0, reason;
  for (const f of batch) {
    try {
      if (f.size > 64*1024*1024) throw new Error('文件超过 64 MiB');
      await request('/api/upload?name='+encodeURIComponent(f.name),f);
      count++;
    } catch (error) { reason = f.name + ' · ' + error.message; if (!data) return; }
  }
  await load();
  message('上传成功 ' + count + ' / ' + batch.length + (reason ? ' · ' + reason : ''));
});
$('login').onsubmit = e => {
  e.preventDefault();
  act(async () => {
    await request('/api/login',{password:$('password').value});
    $('password').value = '';
    await load(true);
  });
};
$('logout').onclick = () => act(async () => { await request('/api/logout',{}); history.replaceState(null,'','/'); location.reload(); });
window.onhashchange = render;
document.addEventListener('visibilitychange',() => {
  if (!document.hidden && data && !['#settings','#gallery'].includes(location.hash)) act(() => load());
});
act(async () => {
  signIn();
  if ((await request('/api/session')).admin) await load(true);
});
