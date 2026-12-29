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
} from "../../test/native/session-mail/bench";

/** @internal In these rows `retry_after_ms` 1000 is this stand-in's own number; the real service draws it from a range, so another test accepts any value in that range. */
const ORDERS = [
  {
    name: "the number of a list that both stores lost holds every later write above it, also after the log goes back again",
    start:
      "At time 1800000000000 sign in following ACME-1 at log-1 list 1 and save both stores, then add ACME-2 at list 2.",
    events:
      "Restore both stores to list 1 with the same ids, grow the log to 2 and send list on base log-1/2. Restore the log alone to list 1, deny ACME-1 with no_right and heartbeat with mail. Grow the log to 2, heartbeat again, then send the whole list ACME-2 on base log-1/2.",
    wants:
      "The first answer is no_list. The first heartbeat names list 1 with nothing in taken_off, and the log stays at 1; the second names list 3. The whole list names base 2, which is lower now, and is answered changed with list 3 and the gap for its lost list: no topic, since ACME-2 stood only in the lost list, and ACME-1 in taken_off.",
    calls:
      "Part 2, How a list goes back: Under the same `log_id` no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a `base` names for this session. Part 2: If `base` names a lower number, the answer is `changed`. But first the service looks whether the list of `base` still stands in the log.",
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
      expect(await program.known()).toEqual(
        expect.objectContaining({ list_seq: 1n, taken_off: new Map() })
      );
      expect(service.moment().log.last).toBe(1n);
      service.growLog(2n);
      expect((await program.known()).list_seq).toBe(3n);
      const taken_off = new Map([["no_right", [A]]]);
      expect(await program.list({ base, whole: true, add: [B] })).toMatchObject({
        status: "changed",
        list: expect.objectContaining({ list_seq: 3n, topics: [], taken_off }),
        gap: openLost(0),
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
    name: "a topic that the service took off is told at once after a restore of both stores that kept the list of the base",
    start:
      "At time 1800000000000 program-1 signs in following ACME-2 at log-1 list 1, and program-2 adds ACME-1 at list 2.",
    events:
      "Deny ACME-1 with no_right and heartbeat with mail, losing the answer. Restore both stores as they are, as log-2 and records-2. Program-1 sends list on base log-1/1, then its whole list ACME-2 on that base, and names ACME-1 in saved on the list of that answer.",
    wants:
      "Both answers are changed with log-2 list 3, which follows ACME-2 and has ACME-1 in taken_off under no_right, and without a gap for the base. The list that is stored with saved has ACME-1 no more.",
    calls:
      "Part 2: A `base` from before a recovery of the log counts as it stands if the log kept its list. Part 2, whole_wanted: The proof of part 2 comes first: a `base` from before counts if the log has kept its list, by its number or by its `write`, and is then answered as any other, also while `every` stands.",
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
      for (const change of [{ base }, { base, whole: true, add: [B] }]) {
        const answer = await program.list(change);
        expect(answer).toMatchObject({ status: "changed", list: { log_id: "log-2" } });
        expect(answer).toEqual(
          expect.objectContaining({
            list: expect.objectContaining({ list_seq: 3n, topics: [B], taken_off }),
          })
        );
        expect(answer).not.toHaveProperty("gap");
      }
      const told = await program.stored({ base: service.list(SESSION) ?? null, saved: [A] });
      expect(told.list.taken_off).toEqual(new Map());
    },
  },
  {
    name: "a topic that the service took off is told through a restore of both stores and a whole list without it",
    start:
      "At time 1800000000000 program-1 signs in following ACME-2 at log-1 list 1, and program-2 adds ACME-1 at list 2.",
    events:
      "Deny ACME-1 with no_right and heartbeat with mail, losing the answer. Restore both stores as they are, as log-2 and records-2. Program-1 sends list on a base of null, then its whole list ACME-2 on null, heartbeats, and names ACME-1 in saved.",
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
      expect(await program.list()).toEqual({ status: "no_list" });
      const { list } = await program.stored({ whole: true, add: [B] });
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
      expect(await program.stored({ base: service.list(SESSION) ?? null })).toMatchObject({
        list: { log_id: "log-2", list_seq: 2n },
      });
      expect(service.gaps(SESSION)).toEqual([lost(0)]);
    },
  },
];

test.each(ORDERS)("$name", async ({ play }) => play());
