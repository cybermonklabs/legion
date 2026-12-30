import { expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  C,
  listAt,
  openLost,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

const BASE = listAt(3, 3);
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
      "The first answer is no_list with one open_start gap since 72 hours before time 1800000000000, and the log stays at 3. The first whole list is unavailable for 1000 milliseconds: it rests on list 2, and the log holds list 1. That loss joins the gap, which keeps its since, and list 2 goes back in as list 4. The second whole list is answered changed with list 4, ACME-1 and ACME-2, and with that one gap under a new gap_id, and nothing follows ACME-3.",
    calls:
      "Part 2, Envoy-List-Before: The log takes the write only under that condition, so the number is right for each entry that stands.",
    play: async () => {
      const { service, program } = await lostThird();
      service.growLog(3n);
      expect(await program.list({ base: BASE })).toEqual({ status: "no_list" });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      expect(service.moment().log.last).toBe(3n);
      expect(await program.list(WHOLE)).toEqual(TRY_AGAIN);
      const before = service.gaps(SESSION);
      expect(before).toEqual([openLost(0)]);
      const answer = await program.list(WHOLE);
      const [gap] = service.gaps(SESSION);
      expect(answer).toMatchObject({
        status: "changed",
        list: { log_id: "log-1", list_seq: 4n, topics: [A, B] },
        gap,
      });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      expect(gap?.gap_id).not.toBe(before[0]?.gap_id);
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
      "The answer is no_list, and its open_start gap stands at once. The log remains at 2 through both heartbeats; no repair may take number 3. The first of them finds that the log lacks list 2: that loss joins the gap, which keeps its since and gets a new gap_id, and the second changes nothing. Once the log is at 3, list 2 goes back in as list 4, again without another gap.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program, pass } = await lostThird();
      service.growLog(2n);
      expect(await program.list({ start: false, base: BASE })).toEqual({ status: "no_list" });
      const ids = service.gaps(SESSION).map(({ gap_id }) => gap_id);
      for (const ms of [60_000, 1_000]) {
        await pass(ms);
        expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: false });
        expect(service.gaps(SESSION)).toEqual([openLost(0)]);
        ids.push(...service.gaps(SESSION).map(({ gap_id }) => gap_id));
      }
      expect(ids[1]).not.toBe(ids[0]);
      expect(ids[2]).toBe(ids[1]);
      expect(service.snapshot().log.last).toBe(2n);
      service.growLog(3n);
      expect(await program.known()).toMatchObject({ list_seq: 4n, list_read: true });
      expect(service.gaps(SESSION).map(({ gap_id }) => gap_id)).toEqual(ids.slice(1, 2));
    },
  },
  {
    name: "a base that met a short log holds a heartbeat's repair until that log reaches it",
    start:
      "At time 1800000000000 restore log-1 to list 1 with ACME-1 and records-1 to finished list 2 with ACME-1 plus ACME-2, after losing list 3 from both stores.",
    events:
      "Grow log-1 to 2; ask list on base 3. After 1000 milliseconds heartbeat with mail, read mail and send the whole three-topic list on that base. Then grow to 3, heartbeat again, retry base 3, send that whole list twice and read mail.",
    wants:
      "The first list is no_list with one open_start gap since 72 hours before time 1800000000000. The heartbeat names list 2 with list_read false, mail and the whole list are unavailable/1000, there is still that one gap, and no write takes number 3. Once the log reaches 3 the heartbeat names list 2 and retry gets no_list. The next whole list is unavailable/1000: it rests on list 2, which the log lacks, so that loss joins the gap, and list 2 goes back in as list 4. The last is answered changed with list 4, ACME-1 and ACME-2, and with the gap, and mail comes.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program, pass } = await lostThird();
      service.growLog(2n);
      expect(await program.list({ base: BASE })).toEqual({ status: "no_list" });
      await pass(1_000);
      expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: false, gaps: true });
      expect(await program.mail()).toEqual(TRY_AGAIN);
      expect(await program.list(WHOLE)).toEqual(TRY_AGAIN);
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      expect(service.snapshot().log.last).toBe(2n);
      service.growLog(3n);
      expect((await program.known()).list_seq).toBe(2n);
      expect(await program.list({ base: BASE })).toEqual({ status: "no_list" });
      expect(await program.list(WHOLE)).toEqual(TRY_AGAIN);
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      expect(await program.list(WHOLE)).toMatchObject({
        status: "changed",
        list: { list_seq: 4n, topics: [A, B] },
        gap: openLost(0),
      });
      expect((await program.page()).gaps).toEqual([openLost(0)]);
    },
  },
  {
    name: "a list that the log lacks goes back in by itself once the whole one has not come within a minute",
    start:
      "At time 1800000000000 restore log-1 to list 1 with ACME-1 and records-1 to finished list 2 with ACME-1 plus ACME-2, after losing list 3 from both stores. Grow log-1 to 3.",
    events:
      "Send list on base log-1/3. Heartbeat with mail 59999 and 60000 milliseconds later, then send list on base log-1/3 again. Restore log-1 to list 1 once more, grow it to 6 and send list on base log-1/6.",
    wants:
      "The first answer is no_list. The first heartbeat names list 2 with list_read false and the log stays at 3; the second names list 4 with list_read true. Base 3 is then answered changed, with the gap for its list. Base 6 is lost anew: it is answered no_list, and its minute begins with that answer.",
    calls:
      "Part 2, How a list goes back: The older list stays in force meanwhile, and is renewed at once if the whole one has not come within a minute, so that fan-out's row names a list that stands.",
    play: async () => {
      const { service, program, pass } = await lostThird();
      const { log } = service.moment();
      service.growLog(3n);
      expect(await program.list({ base: BASE })).toEqual({ status: "no_list" });
      await pass(59_999);
      expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: false });
      expect(service.moment().log.last).toBe(3n);
      await pass(1);
      expect(await program.known()).toMatchObject({ list_seq: 4n, list_read: true });
      const [gap] = service.gaps(SESSION);
      const changed = await program.list({ base: BASE });
      expect(changed).toMatchObject({ status: "changed", gap: openLost(0) });
      expect("gap" in changed && changed.gap?.gap_id).not.toBe(gap?.gap_id);
      service.restore({ log });
      service.growLog(6n);
      const base = listAt(6, 0);
      expect(await program.list({ base })).toEqual({ status: "no_list" });
      expect(service.moment().log.last).toBe(6n);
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
