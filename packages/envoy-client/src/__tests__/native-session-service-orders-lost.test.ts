import { expect, test } from "bun:test";
import {
  A,
  at,
  B,
  bench,
  C,
  openLost,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

const BASE = { log_id: "log-1", list_seq: 3n };
const WHOLE = { whole: true, base: BASE, add: [A, B, C] };

async function lostThird() {
  const all = bench();
  const first = await all.program.signIn();
  const { log } = all.service.moment();
  const second = await all.program.stored({ start: false, base: first, add: [B] });
  const { records } = all.service.moment();
  await all.program.stored({ start: false, base: second.list, add: [C] });
  all.service.restore({ log, records });
  return all;
}

/** @internal The table of `native-session-service-orders.test.ts`, for a list that both stores have lost while the log
 * lacks the finished copy too. */
const ORDERS = [
  {
    name: "a repair above a lost base does not turn that loss into a changed list",
    start:
      "At time 1800000000000 restore log-1 to list 1 with ACME-1 and records-1 to finished list 2 with ACME-1 plus ACME-2, after losing list 3 with ACME-3 from both stores.",
    events:
      "Grow log-1 to 3. Send list on base log-1/3, then send the same whole list ACME-1, ACME-2 and ACME-3 on that base twice.",
    wants:
      "The first answer is no_list with one open_start gap since 72 hours before time 1800000000000, and the log stays at 3. The first whole list is unavailable for 1000 milliseconds: it rests on list 2, and the log holds list 1. That loss joins the gap, one millisecond earlier, and list 2 goes back in as list 4. The second whole list is answered changed with list 4, ACME-1 and ACME-2, and nothing follows ACME-3.",
    calls:
      "Part 2, Envoy-List-Before: The log takes the write only under that condition, so the number is right for each entry that stands.",
    play: async () => {
      const { service, program } = await lostThird();
      service.growLog(3n);
      expect(await program.list({ base: BASE })).toEqual({ status: "no_list" });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      expect(service.moment().log.last).toBe(3n);
      expect(await program.list(WHOLE)).toEqual(TRY_AGAIN);
      expect(service.gaps(SESSION)).toEqual([openLost(-1)]);
      expect(await program.list(WHOLE)).toMatchObject({
        status: "changed",
        list: { log_id: "log-1", list_seq: 4n, topics: [A, B] },
      });
      expect(service.list(SESSION)?.topics).toEqual([A, B]);
    },
  },
  {
    name: "a base that names a lost list holds every repair write until the log has reached it",
    start:
      "At time 1800000000000 save log-1 after list 1 follows topic ACME-1. Save records-1 after list 2 adds ACME-2, then write list 3 adding ACME-3.",
    events:
      "Restore log-1 to list 1 and records-1 to list 2, retaining both identities. Grow the log only to 2 and send list with base log-1/3. Heartbeat with mail 60000 and 61000 milliseconds later, then grow the log to 3 and heartbeat again.",
    wants:
      "The answer is no_list, and its open_start gap stands at once. The log remains at 2 through both heartbeats, which name list 2 and add no gap; no repair may take number 3. Once the log is at 3, the renewal that is due since the minute finds that it lacks list 2: that loss joins the gap one millisecond earlier, and list 2 goes back in as list 4.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program, pass } = await lostThird();
      service.growLog(2n);
      expect(await program.list({ start: false, base: BASE })).toEqual({ status: "no_list" });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      for (const ms of [60_000, 1_000]) {
        await pass(ms);
        expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: false });
        expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      }
      expect(service.snapshot().log.last).toBe(2n);
      service.growLog(3n);
      expect(await program.known()).toMatchObject({ list_seq: 4n, list_read: true });
      expect(service.gaps(SESSION)).toEqual([openLost(-1)]);
    },
  },
  {
    name: "a base that met a short log holds a heartbeat's repair until that log reaches it",
    start:
      "At time 1800000000000 restore log-1 to list 1 with ACME-1 and records-1 to finished list 2 with ACME-1 plus ACME-2, after losing list 3 from both stores.",
    events:
      "Grow log-1 to 2; ask list on base 3. After 1000 milliseconds heartbeat with mail, read mail and send the whole three-topic list on that base. Then grow to 3, heartbeat again, retry base 3, send that whole list twice and read mail.",
    wants:
      "The first list is no_list with one open_start gap since 72 hours before time 1800000000000. The heartbeat names list 2 with list_read false and mail comes, since nobody knows yet that the log lacks list 2. The whole list is unavailable/1000, no gap is added, and no write takes number 3. Once the log reaches 3 the heartbeat names list 2 and retry gets no_list. The next whole list is unavailable/1000: it rests on list 2, which the log lacks, so that loss joins the gap one millisecond earlier, and list 2 goes back in as list 4. The last is answered changed with list 4, ACME-1 and ACME-2, and mail comes.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program, pass } = await lostThird();
      service.growLog(2n);
      expect(await program.list({ base: BASE })).toEqual({ status: "no_list" });
      await pass(1_000);
      expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: false, gaps: true });
      expect((await program.page()).gaps).toEqual([openLost(0)]);
      expect(await program.list(WHOLE)).toEqual(TRY_AGAIN);
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      expect(service.snapshot().log.last).toBe(2n);
      service.growLog(3n);
      expect((await program.known()).list_seq).toBe(2n);
      expect(await program.list({ base: BASE })).toEqual({ status: "no_list" });
      expect(await program.list(WHOLE)).toEqual(TRY_AGAIN);
      expect(service.gaps(SESSION)).toEqual([openLost(-1)]);
      expect(await program.list(WHOLE)).toMatchObject({
        status: "changed",
        list: { list_seq: 4n, topics: [A, B] },
      });
      expect((await program.page()).gaps).toEqual([openLost(-1)]);
    },
  },
  {
    name: "a list that the log lacks goes back in by itself once the whole one has not come within a minute",
    start:
      "At time 1800000000000 restore log-1 to list 1 with ACME-1 and records-1 to finished list 2 with ACME-1 plus ACME-2, after losing list 3 from both stores. Grow log-1 to 3.",
    events:
      "Send list on base log-1/3. Heartbeat with mail 59999 and 60000 milliseconds later, then send list on base log-1/3 again. Restore log-1 to list 1 once more, grow it to 6 and send list on base log-1/6.",
    wants:
      "The first answer is no_list. The first heartbeat names list 2 with list_read false, mail comes and the log stays at 3; the second names list 4 with list_read true. Base 3 is then answered changed. Base 6 is lost anew: it is answered no_list, and its minute begins with that answer.",
    calls:
      "Part 2, How a list goes back: The older list stays in force meanwhile, and is renewed at once if the whole one has not come within a minute, so that fan-out's row names a list that stands.",
    play: async () => {
      const { service, program, pass } = await lostThird();
      const { log } = service.moment();
      service.growLog(3n);
      expect(await program.list({ base: BASE })).toEqual({ status: "no_list" });
      await pass(59_999);
      expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: false });
      expect((await program.page()).gaps).toEqual([openLost(0)]);
      expect(service.moment().log.last).toBe(3n);
      await pass(1);
      expect(await program.known()).toMatchObject({ list_seq: 4n, list_read: true });
      expect(await program.list({ base: BASE })).toMatchObject({ status: "changed" });
      service.restore({ log });
      service.growLog(6n);
      const base = { log_id: "log-1", list_seq: 6n };
      expect(await program.list({ base })).toEqual({ status: "no_list" });
      expect(service.moment().log.last).toBe(6n);
    },
  },
  {
    name: "a topic is not taken off at the number of a list that both stores lost",
    start:
      "At time 1800000000000 save both stores after list 1 follows ACME-1. Add ACME-2 as list 2, and let a heartbeat name it as read by fan-out.",
    events:
      "Restore both stores to list 1 with the same ids, deny ACME-1 with no_right and heartbeat. Send saved ACME-1 on base log-1/2. Grow the log to 2 and heartbeat again.",
    wants:
      "The first heartbeat names list 1 with list_read false, gaps true and nothing in taken_off, and the log stays at 1. The answer is no_list, and one open_start gap tells the loss of ACME-2. Only the last heartbeat takes ACME-1 off, in list 3.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program } = bench();
      const first = await program.signIn();
      const { log, records } = service.moment();
      const { list: base } = await program.stored({ start: false, base: first, add: [B] });
      expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true });
      service.restore({ log, records });
      service.topic(A, { refused: "no_right" });
      expect(await program.known()).toEqual(
        expect.objectContaining({
          list_seq: 1n,
          list_read: false,
          gaps: true,
          taken_off: new Map(),
        })
      );
      expect(await program.list({ start: false, base, saved: [A] })).toEqual({ status: "no_list" });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      expect(service.moment().log.last).toBe(1n);
      service.growLog(2n);
      expect((await program.known()).list_seq).toBe(3n);
      expect(service.list(SESSION)?.topics).toEqual([]);
    },
  },
  {
    name: "a copy under another identity that is passed over still holds its number",
    start:
      "At time 1800000000000 save the log after list 1 follows ACME-1 and hold fan-out back, so only the records know a later list. Add ACME-2 as list 2 and save the records.",
    events:
      "Restore the log with its id and the records as records-2, deny ACME-1 with no_right and heartbeat twice. Grow the log to 2 and heartbeat again.",
    wants:
      "The first two heartbeats name list 1 and a gap and take nothing off, and the log stays at 1. The third takes ACME-1 off in list 3, never in list 2.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program } = bench();
      const first = await program.signIn();
      const { log } = service.moment();
      service.holdFanout(true);
      await program.stored({ start: false, base: first, add: [B] });
      const { records } = service.moment();
      service.restore({ log, records }, { records: "records-2" });
      service.topic(A, { refused: "no_right" });
      expect(await program.known()).toMatchObject({ list_seq: 1n, gaps: true });
      expect(await program.known()).toMatchObject({ list_seq: 1n, gaps: true });
      expect(service.moment().log.last).toBe(1n);
      service.growLog(2n);
      expect((await program.known()).list_seq).toBe(3n);
    },
  },
  {
    name: "a gap of fan-out holds the number of the log that it names",
    start:
      "At time 1800000000000 sign in with ACME-1 at log-1/1 and save the log. Grow it to 9, store a gap of fan-out that names 9, and confirm it with place 1.",
    events:
      "Restore the log with its id. Add ACME-2 on base log-1/1 now, with the log grown to 3, and with the log grown to 9.",
    wants:
      "The first two hear unavailable, and the log stays at 1 and at 3. The third is stored as list 10.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program } = bench();
      const base = await program.signIn();
      const { log } = service.moment();
      service.growLog(9n);
      service.storeGap(SESSION, { last_lost_log_seq: 9n });
      const { gaps } = await program.page();
      await program.receipt({ place: at(1, 9), gaps });
      service.restore({ log });
      const change = { start: false, base, add: [B] };
      expect(await program.list(change)).toEqual(TRY_AGAIN);
      expect(service.moment().log.last).toBe(1n);
      service.growLog(3n);
      expect(await program.list(change)).toEqual(TRY_AGAIN);
      expect(service.moment().log.last).toBe(3n);
      service.growLog(9n);
      expect((await program.stored(change)).list.list_seq).toBe(10n);
    },
  },
  {
    name: "a loss that the records have forgotten is told once while the log is short",
    start:
      "At time 1800000000000 save the empty log, sign in with ACME-1 as list 1 and save the records. Restore the empty log, grow it to 1, and let a write find that the log lacks the list, which goes back as list 2. Save the log and store a message as number 3.",
    events:
      "Restore the saved log and records with their ids, send a change on log-1/2 twice and heartbeat. Confirm the gap and heartbeat again.",
    wants:
      "Both changes are unavailable for 1000 milliseconds, since the log has not reached 3. The first notes one open_start gap, and nothing after it changes that one. Each heartbeat names list 2, and after the receipt no gap is left although the log stays at 2.",
    calls: "Part 3, gaps: a receipt ends the one that it names, and none is shown twice.",
    play: async () => {
      const { service, program, store } = bench();
      const { log: empty } = service.moment();
      const base = await program.signIn();
      const { records } = service.moment();
      service.restore({ log: empty });
      service.growLog(1n);
      expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
      expect((await program.known()).list_seq).toBe(2n);
      const { log } = service.moment();
      store(1);
      service.restore({ log, records });
      const second = { log_id: base.log_id, list_seq: 2n };
      expect(await program.list({ start: false, base: second })).toEqual(TRY_AGAIN);
      const gaps = service.gaps(SESSION);
      expect(gaps).toEqual([openLost(0)]);
      expect(await program.list({ start: false, base: second })).toEqual(TRY_AGAIN);
      expect(service.gaps(SESSION)).toEqual(gaps);
      expect(await program.known()).toMatchObject({ list_seq: 2n, gaps: true });
      expect(service.gaps(SESSION)).toEqual(gaps);
      await program.receipt({ gaps });
      expect(await program.known()).toMatchObject({ list_seq: 2n, gaps: false });
      expect(service.moment().log.last).toBe(2n);
    },
  },
  {
    name: "a closed topic and an own end are written only on a list that the log holds",
    start:
      "At time 1800000000000, twice and apart, restore log-1 to list 1 with ACME-1 and records-1 to finished list 2 with ACME-1 plus ACME-2, after losing list 3 from both stores. Grow log-1 to 3 and send list on base log-1/3.",
    events:
      "In the first state deny ACME-1 with no_right and heartbeat with mail twice. In the second send the session's own end by the id of list 2 while no gap can be written, then twice more once one can.",
    wants:
      "The first heartbeat's mail is unknown for 1000 milliseconds and list 2 goes back in as list 4; the second names list 5 with ACME-1 taken off. The first end is unavailable and the log stays at 3, the second is unavailable and list 2 goes back in as list 4, and the third is answered ended.",
    calls:
      "Part 2, Envoy-List-Before: The log takes the write only under that condition, so the number is right for each entry that stands.",
    play: async () => {
      const { service, program } = await lostThird();
      service.growLog(3n);
      await program.list({ base: BASE });
      service.topic(A, { refused: "no_right" });
      expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
      expect(service.list(SESSION)).toMatchObject({ list_seq: 4n, topics: [A, B] });
      const { list_seq, taken_off } = await program.known();
      expect(list_seq).toBe(5n);
      expect(taken_off).toEqual(new Map([["no_right", [A]]]));
      const other = await lostThird();
      other.service.growLog(3n);
      await other.program.list({ base: BASE });
      const list_id = other.service.list(SESSION)?.list_id ?? "";
      other.service.settings.canNoteGaps = false;
      expect(await other.program.end(list_id)).toEqual(TRY_AGAIN);
      expect(other.service.moment().log.last).toBe(3n);
      other.service.settings.canNoteGaps = true;
      expect(await other.program.end(list_id)).toEqual(TRY_AGAIN);
      expect(other.service.list(SESSION)?.list_seq).toBe(4n);
      expect(await other.program.end(list_id)).toEqual({ status: "ended" });
      expect(other.service.list(SESSION)).toBeUndefined();
    },
  },
];

test.each(ORDERS)("$name", async ({ play }) => play());
