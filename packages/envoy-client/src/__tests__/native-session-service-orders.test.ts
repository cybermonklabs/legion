import { expect, test } from "bun:test";
import {
  A,
  at,
  B,
  bench,
  C,
  lost,
  openLost,
  Program,
  rightsTo,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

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

/** @internal In these rows `retry_after_ms` 1000 is this stand-in's own number; the real service draws it from a range, so another test accepts any value in that range. */
const ORDERS = [
  {
    name: "the number of a list that both stores lost holds every later write above it, also after the log goes back again",
    start:
      "At time 1800000000000 sign in following ACME-1 at log-1 list 1 and save both stores, then add ACME-2 at list 2.",
    events:
      "Restore both stores to list 1 with the same ids, grow the log to 2 and send list on base log-1/2. Restore the log alone to list 1, deny ACME-1 with no_right and heartbeat with mail. Grow the log to 2, heartbeat again, then send the whole list ACME-2 on base log-1/2.",
    wants:
      "The first answer is no_list. The first mail part is unknown for 1000 milliseconds and the log stays at 1; the second names list 3. The whole list is stored as list 4 and not answered changed.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program } = bench();
      const first = await program.signIn();
      const { log, records } = service.moment();
      const { list: base } = await program.stored({ start: false, base: first, add: [B] });
      service.restore({ log, records });
      service.growLog(2n);
      expect(await program.list({ base })).toEqual({ status: "no_list" });
      service.restore({ log });
      service.topic(A, { refused: "no_right" });
      expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
      expect(service.moment().log.last).toBe(1n);
      service.growLog(2n);
      expect((await program.known()).list_seq).toBe(3n);
      expect(await program.stored({ base, whole: true, add: [B] })).toMatchObject({
        list: { list_seq: 4n, topics: [B] },
      });
    },
  },
  {
    name: "a copy lost after a restore and before the next call is named in the gap of that call",
    start:
      "At time 1800000000000 the session follows ACME-1 at log-1 list 1; mailbox-1 is empty and records-1 holds no gap.",
    events:
      "Restore the empty mailbox as mailbox-2. Before the next call store message 1 at mailbox sequence 1/log-1 sequence 2 and lose both its live frame and the stored copy. Read the page, confirm its gap and read again.",
    wants:
      "The page has one gap, which names mailbox-2 sequence 1 with since 72 hours before time 1800000000000 and open_start true, no copies, and through sequence 1/log-1 sequence 2. After the receipt no gap is open.",
    calls:
      "Part 1, gaps: The service notes a gap before it answers, so this is true in the first answer after a loss.",
    play: async () => {
      const { service, program, store } = bench();
      await program.signIn();
      service.restore({ mailboxes: service.moment().mailboxes }, { mailboxes: "mailbox-2" });
      service.planLive(program.connection, "lost");
      store(1);
      service.loseCopy(SESSION, 1n);
      const page = await program.page();
      expect(page.gaps).toEqual([openLost(0, 1, "mailbox-2")]);
      expect(page.copies).toEqual([]);
      expect(page.through).toEqual(new Map([[SESSION, at(1, 2)]]));
      await program.receipt({ mailbox_id: "mailbox-2", gaps: page.gaps });
      expect((await program.page()).gaps).toEqual([]);
    },
  },
  {
    name: "a topic that the service took off is told through a restore of both stores and a whole list without it",
    start:
      "At time 1800000000000 program-1 signs in following ACME-2 at log-1 list 1, and program-2 adds ACME-1 at list 2.",
    events:
      "Deny ACME-1 with no_right and heartbeat with mail, losing the answer. Restore both stores as they are, as log-2 and records-2. Program-1 sends list on base log-1/1, then its whole list ACME-2 on that base, heartbeats, and names ACME-1 in saved.",
    wants:
      "The first answer is no_list. The stored whole list and the heartbeat after it both have ACME-1 in taken_off under no_right; the list that is stored with saved has it no more.",
    calls:
      "Part 2, taken_off: It stays in the list until the host has it, so an answer that is lost loses nothing.",
    play: async () => {
      const { service, clock, program } = bench();
      const base = await program.signIn([B]);
      await new Program(service, clock, "program-2").stored({ base, add: [A] });
      service.topic(A, { refused: "no_right" });
      service.plan("heartbeat", { answer: "lost" });
      await expect(program.beat()).rejects.toThrow("no answer");
      const { log, records } = service.moment();
      service.restore({ log, records }, { log: "log-2", records: "records-2" });
      const taken_off = new Map([["no_right", [A]]]);
      expect(await program.list({ base })).toEqual({ status: "no_list" });
      const { list } = await program.stored({ base, whole: true, add: [B] });
      expect(list.topics).toEqual([B]);
      expect(list.taken_off).toEqual(taken_off);
      expect((await program.known()).taken_off).toEqual(taken_off);
      const told = await program.stored({ start: false, base: list, saved: [A] });
      expect(told.list.taken_off).toEqual(new Map());
    },
  },
  {
    name: "after a loss of the records alone fan-out copies by the newer list of the log before any call",
    start:
      "At time 1800000000000 sign in under rights to ACME at log-1 list 1 and save records-1, then sign in under rights to ACME and OTHER at list 2.",
    events:
      "Restore the saved records with the same id. Before the next call store message 1 of project OTHER, deliver live frames and read the page under the wider rights.",
    wants:
      "The wider connection gets the live copy and the narrower one gets none. The live copy and the page both name list 2, and looking at the list changes no store.",
    calls:
      "Part 2, Envoy-List-Count: Of two entries the one with the higher number is the newer one, wherever they stand in the log.",
    play: async () => {
      const { service, clock, program, store, pass } = bench();
      const base = await program.signIn();
      const { records } = service.moment();
      const wider = new Program(service, clock, "program-1", rightsTo("ACME", "OTHER"));
      await wider.stored({ base });
      service.restore({ records });
      const before = service.moment();
      service.list(SESSION);
      expect(service.moment()).toEqual(before);
      store(1, { project: "OTHER" });
      await pass(0);
      expect(wider.live()).toMatchObject([{ seq: 1n, list_seq: 2n }]);
      expect(program.live()).toEqual([]);
      expect((await wider.page()).copies).toMatchObject([{ seq: 1n, list_seq: 2n }]);
    },
  },
  {
    name: "a log restored to before the list, under a new id, gets the finished copy written back",
    start:
      "At time 1800000000000 sign in following ACME-1 at log-1 list 1 and save the log, then add ACME-2 at list 2.",
    events: "Restore the saved log as log-2 and heartbeat with mail.",
    wants:
      "The heartbeat names log-2 list 2, which follows ACME-1 and ACME-2 and stands in the log, and one gap for the end of the log is open.",
    calls:
      "Part 2: After a loss of the log alone, the service still has the list: it writes its own copy back into the log.",
    play: async () => {
      const { service, program } = bench();
      const base = await program.signIn();
      const { log } = service.moment();
      await program.stored({ start: false, base, add: [B] });
      service.restore({ log }, { log: "log-2" });
      expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 2n });
      expect(service.moment().log.lists.get(SESSION)?.list).toMatchObject({
        log_id: "log-2",
        list_seq: 2n,
        topics: [A, B],
      });
      expect(service.gaps(SESSION)).toEqual([lost(0)]);
    },
  },
  {
    name: "a repair above a lost base does not turn that loss into a changed list",
    start:
      "At time 1800000000000 restore log-1 to list 1 with ACME-1 and records-1 to finished list 2 with ACME-1 plus ACME-2, after losing list 3 with ACME-3 from both stores.",
    events:
      "Grow log-1 to 3. Send list on base log-1/3, then resend that same base with whole true and ACME-1, ACME-2 and ACME-3.",
    wants:
      "The first answer is no_list, and the two losses are one gap with open_start, one millisecond more than 72 hours before time 1800000000000; the whole retry stores all three topics. A service rewrite must not make base 3 look merely older.",
    calls: "Part 2: If it has not, the service notes a gap, and the answer is `no_list`.",
    play: async () => {
      const { service, program } = await lostThird();
      service.growLog(3n);
      const base = { log_id: "log-1", list_seq: 3n };
      expect(await program.list({ base })).toEqual({ status: "no_list" });
      expect(service.gaps(SESSION)).toEqual([openLost(-1)]);
      expect(await program.stored({ whole: true, base, add: [A, B, C] })).toMatchObject({
        list: { log_id: "log-1", topics: [A, B, C] },
      });
    },
  },
  {
    name: "a base that names a lost list holds every repair write until the log has reached it",
    start:
      "At time 1800000000000 save log-1 after list 1 follows topic ACME-1. Save records-1 after list 2 adds ACME-2, then write list 3 adding ACME-3.",
    events:
      "Restore log-1 to list 1 and records-1 to list 2, retaining both identities. Grow the log only to 2 and send list with base log-1/3.",
    wants:
      "The answer is unavailable with retry_after_ms 1000. The log remains at 2; no repair may take number 3.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program } = await lostThird();
      service.growLog(2n);
      const base = { log_id: "log-1", list_seq: 3n };
      expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
      expect(service.snapshot().log.last).toBe(2n);
    },
  },
  {
    name: "a base that met a short log holds a heartbeat's repair until that log reaches it",
    start:
      "At time 1800000000000 restore log-1 to list 1 with ACME-1 and records-1 to finished list 2 with ACME-1 plus ACME-2, after losing list 3 from both stores.",
    events:
      "Grow log-1 to 2; ask list on base 3. After 1000 milliseconds heartbeat with mail. Then grow to 3, heartbeat again, retry base 3, and send the whole three-topic list on that base.",
    wants:
      "The first list is unavailable/1000, the first heartbeat mail is unknown/1000, and no write takes number 3. Once the log reaches 3, retry gets no_list, and the two losses are one gap with open_start, one millisecond more than 72 hours before time 1800000001000, and the whole list stores all three topics.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session.",
    play: async () => {
      const { service, program, pass } = await lostThird();
      service.growLog(2n);
      const base = { log_id: "log-1", list_seq: 3n };
      expect(await program.list({ base })).toEqual(TRY_AGAIN);
      await pass(1_000);
      expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
      expect(service.snapshot().log.last).toBe(2n);
      service.growLog(3n);
      await program.known();
      expect(await program.list({ base })).toEqual({ status: "no_list" });
      expect(service.gaps(SESSION)).toEqual([openLost(999)]);
      expect(await program.stored({ whole: true, base, add: [A, B, C] })).toMatchObject({
        list: { topics: [A, B, C] },
      });
    },
  },
  {
    name: "both stores from before the session's record still ask for the whole list",
    start:
      "At time 1800000000000 save empty records-1; sign in following ACME-1 at log-1 list 1 and save the log, then add ACME-2 at list 2.",
    events:
      "Restore the saved log as log-2 and the empty records as records-2. Send list with null base.",
    wants:
      "The answer is no_list and one unnumbered loss is open with since 72 hours before time 1800000000000 and open_start true, although the restored ACME-1 list remains available to copy by.",
    calls:
      "Part 2: After a restore of both stores a `base` that is null or counts under another `log_id` gets `no_list` too, until a program has stored a list.",
    play: async () => {
      const { service, program } = bench();
      const { records } = service.moment();
      const first = await program.signIn();
      const { log } = service.moment();
      await program.stored({ start: false, base: first, add: [B] });
      service.restore({ log, records }, { log: "log-2", records: "records-2" });
      expect(await program.list()).toEqual({ status: "no_list" });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
    },
  },
  {
    name: "at the same running number the finished copy of the records counts, not the entry in the log",
    start:
      "At time 1800000000000 sign in with ACME-1 at count 1/list 1. Save both stores, then add ACME-2 at count 2 and save those records.",
    events:
      "Restore count-1 log and records with the same ids; add ACME-3 at count 2. Restore only the saved finished ACME-1 plus ACME-2 records, and heartbeat.",
    wants: "ACME-1 plus ACME-2 wins the count-2 tie, rather than the log's ACME-1 plus ACME-3.",
    calls:
      "Part 2, Envoy-List-Count: At the same number the one that the service's copy holds as finished counts.",
    play: async () => {
      const { service, program } = bench();
      const first = await program.signIn();
      const initial = service.moment();
      await program.stored({ start: false, base: first, add: [B] });
      const { records } = service.moment();
      service.restore({ log: initial.log, records: initial.records });
      await program.stored({ start: false, base: first, add: [C] });
      service.restore({ records });
      await program.known();
      expect(service.list(SESSION)?.topics).toEqual([A, B]);
    },
  },
  {
    name: "a log restored with the same entry adopts its new identity without another write",
    start:
      "At time 1800000000000 log-1 and records-1 contain the same finished ACME-1 list at number 1, with identical write id and count.",
    events:
      "Restore that exact log snapshot as log-2, heartbeat with mail, ask list with null base, then sign in on the list returned under log-2.",
    wants:
      "The heartbeat and changed list name log-2 list 1, the sign-in stores log-2 list 2, and one gap for the end of the log is open.",
    calls:
      "Part 2, `log_id` in `list.<session>`: It changes alone where the log has a new identity and the entry still stands at its number, by its id: first the gap goes into the session's record, then the copy takes the new identity.",
    play: async () => {
      const { service, program } = bench();
      await program.signIn();
      service.restore({ log: service.moment().log }, { log: "log-2" });
      expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 1n });
      expect(await program.list()).toMatchObject({
        status: "changed",
        list: { log_id: "log-2", list_seq: 1n, topics: [A] },
      });
      expect(await program.stored({ base: { log_id: "log-2", list_seq: 1n } })).toMatchObject({
        list: { log_id: "log-2", list_seq: 2n },
      });
      expect(service.gaps(SESSION)).toEqual([lost(0)]);
    },
  },
];

test.each(ORDERS)("$name", async ({ play }) => play());
