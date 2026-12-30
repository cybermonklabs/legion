import { expect, setSystemTime, test } from 'bun:test';
import { RecordedDispatch } from '@legion/pi-shared/test/recorded-dispatch';
import { temporaryDirectories } from '@legion/test-fixtures/temporary-directories';
import { until } from '@legion/test-fixtures/wait';
import { bootRecordedHost, ConfirmedJournal, earlierRow, personMail, RECORDED_MESSAGE, RECORDED_SESSION } from '../test/confirmed-host';
import { onPassClock, rowProbe, settle } from '../test/extension-harness';
import { inRow } from '../test/listener-stand-in';
import { names, recorded, RUNLINE, runsIn, settlement, typedRows, useRecordedRows, WORDS } from '../test/recorded-rows';

useRecordedRows();
const workDirectory = temporaryDirectories('deepc3-');
const noted = () => earlierRow('custom', { customType: 'envoy-dispatch-handled-attempt', data: { attempt: 1, message_id: RECORDED_MESSAGE } });
const typed = () => earlierRow('message', { message: { role: 'user', content: [{ type: 'text', text: WORDS }], tag: RECORDED_MESSAGE, timestamp: Date.now() - 3600000 } });
const accepted = () => earlierRow('custom', { customType: 'envoy-dispatch-message-taken', data: { session_id: RECORDED_SESSION, message_id: RECORDED_MESSAGE } });

for (const lose of [false, true]) test('Stop queued fallback, discard queued card ' + lose, inRow(async () => {
  const journal = new ConfirmedJournal([noted()]);
  const dispatch = new RecordedDispatch();
  const raw = personMail();
  dispatch.storesAccepted(raw);
  const h = await bootRecordedHost('stopcard-' + lose, journal, { dispatch });
  await h.startTurn();
  const box = h.relay(1, raw, { delivered: 2 });
  await until('queued fallback card', rowProbe(() => h.queuedCards() > 0));
  const withdrawn = await h.pressStop();
  if (lose) h.loseQueued(undefined);
  await h.abortTurn();
  await settlement(h, box);
  await until('Stop answer', rowProbe(() => h.stopAnswers().length > 0));
  console.log('STOP', lose, withdrawn(), h.stopAnswers(), recorded(journal), h.settled(box), h.queuedCards());
  await h.beat(); await h.beat(); await h.endTurn(); await settle();
  console.log('AFTER STOP', lose, h.shown(WORDS).length, journal.cards(WORDS).length, recorded(journal));
}));

for (const copied of [false, true]) test('fork own legacy work with foreign prefix ' + copied, inRow(async () => {
  const original = new ConfirmedJournal([], 'ses_parent');
  const parent = await bootRecordedHost('parent-' + copied, original);
  const topic = 'notifications.team.beta';
  await parent.follow(topic);
  await settle();
  const prefix = original.reopened().rows;
  await parent.kill();
  const journal = new ConfirmedJournal([...(copied ? prefix : []), noted(), typed(), accepted()]);
  const raw = personMail();
  const dispatch = new RecordedDispatch();
  dispatch.storesAccepted(raw);
  const h = await bootRecordedHost('fork-' + copied, journal, { dispatch });
  const box = h.relay(1, raw, { delivered: 2 });
  await settlement(h, box);
  console.log('FORK', copied, h.listed(topic), h.shown(WORDS).length, typedRows(journal).length, dispatch.accepts, (() => { try { return recorded(journal); } catch (e) { return String(e); } })(), h.settled(box), journal.cards(WORDS).length);
}));

for (const [body, refusal] of [[RUNLINE, 'failed'], [RUNLINE, 'stale'], [WORDS, 'stale']] as const) test('failed take fallback card ' + refusal + ' ' + body, inRow(async () => {
  const cwd = workDirectory();
  const journal = new ConfirmedJournal();
  const dispatch = new RecordedDispatch();
  const raw = personMail({ body });
  if (refusal === 'failed') dispatch.storesFailed(raw, 'the delivery failed');
  else {
    const answer = dispatch.answer.bind(dispatch);
    dispatch.answer = (url, init) => url.pathname.endsWith('/accept') ? Response.json({ code: 'ACCEPT_STALE', error: 'too late' }, { status: 409 }) : answer(url, init);
  }
  const h = await bootRecordedHost('failed-' + refusal + body.length, journal, { cwd, dispatch });
  journal.hold(row => names(row, '"kind":"completion"'));
  h.relay(1, raw, { delivered: 2 });
  await until('completion waits', rowProbe(() => journal.waiting().length > 0));
  const kept = journal.reopened('confirmed');
  console.log('FAILED BEFORE', refusal, body, kept.cards(body).length, recorded(kept));
  await h.kill();
  const b = await bootRecordedHost('failedback-' + refusal + body.length, kept, { dispatch, cwd });
  const box2 = b.relay(1, raw, { delivered: 3 });
  await settlement(b, box2);
  console.log('FAILED AFTER', refusal, body, kept.cards(body).length, b.shown(body), b.settled(box2), recorded(kept), runsIn(cwd));
}));

test('after accepted: session manager hangs before queueing', inRow(async () => {
  const cwd = workDirectory();
  const journal = new ConfirmedJournal();
  const h = await bootRecordedHost('postaccept', journal, { cwd });
  const wait = Promise.withResolvers<void>();
  let asked = false;
  const original = h.sessionManager.ensureOnDisk;
  h.sessionManager.ensureOnDisk = async () => { asked = true; await wait.promise; await original(); };
  const box = h.relay(1, personMail({ body: RUNLINE }));
  await until('post-accept ensureOnDisk', rowProbe(() => asked));
  console.log('ENSURE BEFORE', h.dispatch.accepts, journal.reopened().rows.filter(row => names(row, '"state":"queued"')));
  try {
    setSystemTime(new Date(Date.now() + 63000));
    wait.resolve();
    await settlement(h, box);
    console.log('ENSURE AFTER', runsIn(cwd), h.dispatch.replies, h.settled(box));
  } finally { setSystemTime(); }
}));

test('hung save 61000 ms', inRow(async () => {
  const cwd = workDirectory();
  const journal = new ConfirmedJournal();
  const h = await bootRecordedHost('hung-save', journal, { cwd });
  journal.hold(row => names(row, '"state":"queued"'));
  await onPassClock(async clock => {
    const box = h.relay(1, personMail({ body: RUNLINE }));
    await clock.wait('unanswered save', () => journal.waiting().length > 0);
    await clock.steps(61000, 250);
    console.log('OUTAGE BEFORE', h.shown('Envoy inbound'), h.settled(box));
    journal.release();
    await clock.steppingUntil('the command answer', () => h.settled(box).length > 0, 5000, 100);
    console.log('OUTAGE AFTER', h.shown('Envoy inbound'), h.dispatch.replies, h.settled(box), runsIn(cwd));
    expect(h.settled(box)).toEqual(['done']);
  });
}));
