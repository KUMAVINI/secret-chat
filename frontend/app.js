'use strict';

const app = window.go.main.App;
const $ = (id) => document.getElementById(id);
const all = (selector) => document.querySelectorAll(selector);

let state = { phase: '' };

/* What the app says about the room */

function show(next) {
  const before = state.phase;
  state = next;
  if (state.phase === 'home') forgetChat();

  // An ended chat stays readable until the user leaves it.
  const chatting = state.phase === 'chat' || (state.phase === 'over' && $('log').childElementCount > 0);
  $('chat').hidden = !chatting;
  $('page').hidden = chatting;
  $('compose').hidden = state.phase !== 'chat';
  $('ended').hidden = state.phase !== 'over';
  $('quit').hidden = state.phase !== 'chat';
  for (const s of all('section')) s.hidden = s.dataset.phase !== state.phase;

  for (const e of all('.notice')) if (e.id !== 'trouble') e.textContent = state.notice;
  for (const e of all('.peer')) e.textContent = state.peer;
  for (const e of all('.verify')) e.textContent = state.verify;
  if (state.verify) for (const e of all('.verify-small')) e.textContent = state.verify;
  $('invite').textContent = state.invite;
  $('forget').hidden = !state.hasToken;
  $('others').replaceChildren(...(state.others || []).map((name) => {
    const li = document.createElement('li');
    li.textContent = name;
    return li;
  }));
  countDown();

  if (state.phase !== before) focusFor(state.phase);
}

function focusFor(phase) {
  if (phase !== 'token') $('token').value = '';
  if (phase === 'chat') {
    $('code').value = '';
    $('text').focus();
  } else if (phase === 'home') {
    $('name').focus();
  } else if (phase === 'token') {
    $('token').focus();
  } else if (phase === 'waiting') {
    $('copy').focus();
  } else if (!$('page').hidden) {
    // Not a button: a key typed for another window must not let anyone in.
    const title = document.querySelector(`section[data-phase="${phase}"] h1`);
    title.tabIndex = -1;
    title.focus();
  }
}

function countDown() {
  if (state.phase !== 'waiting') return;
  const minutes = Math.max(1, Math.ceil((state.until - Date.now()) / 60000));
  $('until').textContent = `한 번만 쓸 수 있고, ${minutes}분 뒤에는 쓸 수 없습니다. 상대가 들어올 때까지 이 창을 닫지 마세요.`;
}
setInterval(countDown, 5000);

/* The conversation. It exists only here, in the memory of this window. */

const waiting = new Map(); // our messages that have not arrived yet, by number
let arrived = 0; // number of our newest message that has arrived
let sending = Promise.resolve(); // one message at a time, so that they keep their order
let atEnd = true; // the newest message is in view

$('log').onscroll = () => {
  const log = $('log');
  atEnd = log.scrollHeight - log.scrollTop - log.clientHeight < 80;
};
function toEnd() {
  $('log').scrollTop = $('log').scrollHeight;
}
// The log shrinks when the text field grows and when the chat ends.
new ResizeObserver(() => { if (atEnd) toEnd(); }).observe($('log'));

function forgetChat() {
  $('log').replaceChildren();
  $('text').value = '';
  $('trouble').textContent = '';
  waiting.clear();
  arrived = 0;
  atEnd = true;
}

function addMessage(text, mine) {
  const li = document.createElement('li');
  li.className = mine ? 'mine' : 'theirs';
  const p = document.createElement('p');
  p.textContent = text; // text only, never markup
  const info = document.createElement('small');
  info.textContent = new Date().toLocaleTimeString('ko-KR', { hour: 'numeric', minute: '2-digit' });
  li.append(p, info);
  const follow = mine || atEnd;
  $('log').append(li);
  if (follow) toEnd();
  return li;
}

function mark(li, text) {
  let status = li.querySelector('.status');
  if (!status) {
    status = document.createElement('span');
    status.className = 'status';
    li.querySelector('small').prepend(status, document.createElement('br'));
  }
  status.textContent = text;
}

async function send() {
  const text = $('text').value;
  if (!text.trim()) return;
  $('text').value = '';
  $('trouble').textContent = '';
  const li = addMessage(text.trimEnd(), true);
  mark(li, '보내는 중');
  const sent = sending.then(() => app.Send(text));
  sending = sent.catch(() => {});
  try {
    const id = await sent;
    if (id <= arrived) mark(li, '도착');
    else waiting.set(id, li);
  } catch (err) {
    li.remove();
    if (!$('text').value) $('text').value = text;
    $('trouble').textContent = String(err);
  }
}

/* Events from the app */

window.runtime.EventsOn('state', show);
window.runtime.EventsOn('message', (text) => addMessage(text, false));
window.runtime.EventsOn('delivered', (id) => {
  arrived = id; // and all before it
  for (const [n, li] of waiting) {
    if (n > id) continue;
    mark(li, '도착');
    waiting.delete(n);
  }
});

/* The user */

$('open').onclick = () => app.Open($('name').value, false);
$('risk').onclick = () => app.Open($('name').value, true);
$('join').onclick = () => app.Join($('name').value, $('code').value);
$('save').onclick = () => app.SaveToken($('token').value, $('name').value);
$('token').onkeydown = (e) => { if (e.key === 'Enter') $('save').click(); };
$('keys').onclick = () => app.OpenKeysPage();
$('change').onclick = () => app.ChangeToken();
$('forget').onclick = () => app.ForgetToken();
$('approve').onclick = () => app.Approve();
$('deny').onclick = () => app.Deny();
for (const b of all('.leave')) b.onclick = () => app.Leave();

$('copy').onclick = async () => {
  try {
    await app.CopyInvite();
    $('copy').textContent = '복사했습니다';
  } catch (err) {
    $('copy').textContent = String(err);
  }
  setTimeout(() => { $('copy').textContent = '초대 코드 복사'; }, 2500);
};

$('compose').onsubmit = (e) => {
  e.preventDefault();
  send();
  $('text').focus();
};
$('text').onkeydown = (e) => {
  // While a Korean syllable is being composed, Enter only completes it.
  if (e.key !== 'Enter' || e.shiftKey || e.isComposing || e.keyCode === 229) return;
  e.preventDefault();
  send();
};

app.State().then(show);
