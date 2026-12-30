import { expect, test } from "bun:test";
import { A, B, bench, C, openLost, Program, SESSION } from "../../test/native/session-mail/bench";

/** @internal The table of `native-session-service-orders.test.ts`, for a base whose number another list can have. */
const ORDERS = [
  {
    name: "a list of another program that got the number of a lost one does not pass for it once a newer one stands",
    start:
      "At time 1800000000000 program-1 follows ACME-1 at log-1 list 1. Save both stores, store message 1 at mailbox-1 sequence 1/log-1 sequence 2, then program-1 adds ACME-2 at list 3.",
    events:
      "Restore the log and the records with the same ids, and grow the log to 2, the number of the copy that the mailbox still holds. Program-2 adds ACME-3 on base log-1/1, which makes list 3, and removes it, which makes list 4. Program-1 sends a change on its base log-1/3.",
    wants:
      "The answer is changed with list 4, which follows ACME-1 alone, and with a gap since 72 hours before time 1800000000000 and open_start true, under the gap_id that the record has. The change is not stored.",
    calls:
      "Part 2: An entry with another `write`, a message on another subject, or nothing at any of the three servers: that list was lost, and a gap with `open_start` is noted before the answer.",
    play: async () => {
      const { service, clock, program, store } = bench();
      const first = await program.signIn();
      const { log, records } = service.moment();
      store(1);
      const { list: base } = await program.stored({ start: false, base: first, add: [B] });
      service.restore({ log, records });
      service.growLog(2n);
      const other = new Program(service, clock, "program-2");
      const { list: third } = await other.stored({ base: first, add: [C] });
      expect(third.list_seq).toBe(base.list_seq);
      const { list } = await other.stored({ start: false, base: third, remove: [C] });
      const answer = await program.list({ start: false, base, remove: [A] });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      const [gap] = service.gaps(SESSION);
      expect(answer).toEqual({ status: "changed", list, context_id: other.context, gap });
      expect(service.list(SESSION)).toMatchObject({ list_seq: 4n, topics: [A] });
    },
  },
  {
    name: "the number in force under another id is a lost list and takes no change",
    start:
      "At time 1800000000000 program-1 follows ACME-1 at log-1 list 1. Save both stores, then program-1 adds ACME-2 at list 2.",
    events:
      "Restore both stores with the same ids. Program-2 adds ACME-3 on base log-1/1, which makes another list 2. Program-1 heartbeats with mail, sends a change on its base log-1/2, and then its whole list on that base.",
    wants:
      "The heartbeat names list 2 with the write of program-2. Both answers are changed with program-2's list 2 and with a gap that has open_start true. Nothing is stored.",
    calls:
      "Part 2: If `base` names the number in force but another `write`, the list of `base` was lost too: a gap. A gap never decides the status here.",
    play: async () => {
      const { service, clock, program } = bench();
      const first = await program.signIn();
      const { log, records } = service.moment();
      const { list: base } = await program.stored({ start: false, base: first, add: [B] });
      service.restore({ log, records });
      const other = new Program(service, clock, "program-2");
      const { list } = await other.stored({ base: first, add: [C] });
      expect(list.write).not.toBe(base.write);
      expect(await program.known()).toMatchObject({ list_seq: 2n, list_write: list.write });
      const changed = { status: "changed", list, gap: openLost(0) };
      expect(await program.list({ start: false, base, remove: [A] })).toMatchObject(changed);
      expect(await program.list({ whole: true, base, add: [A, B] })).toMatchObject(changed);
      expect(service.list(SESSION)).toEqual(list);
    },
  },
  {
    name: "a base in force counts by the proof of the log while a base of null waits for a whole list",
    start: "At time 1800000000000 program-1 follows ACME-1 at log-1 list 1.",
    events:
      "Restore both stores as they are, as log-2 and records-2. Send list on a base of null, then on base log-1/1.",
    wants:
      "The first answer is no_list. The second is stored as log-2 list 2 with ACME-1, and brings a gap, since it ends the wish for a whole list.",
    calls:
      "Part 2, whole_wanted: The proof of part 2 comes first: a `base` from before counts if the log has kept its list, by its number or by its `write`, and is then answered as any other, also while `every` stands.",
    play: async () => {
      const { service, program } = bench();
      const base = await program.signIn();
      const { log, records } = service.moment();
      service.restore({ log, records }, { log: "log-2", records: "records-2" });
      expect(await program.list()).toEqual({ status: "no_list" });
      expect(await program.stored({ base })).toMatchObject({
        list: { log_id: "log-2", list_seq: 2n, topics: [A] },
        gap: openLost(0),
      });
      expect(await program.list()).toMatchObject({ status: "changed" });
    },
  },
  {
    name: "a lost base under an own end notes its gap before no_list",
    start:
      "At time 1800000000000 program-1 follows ACME-1 at log-1 list 1. Save both stores, then program-1 adds ACME-2 at list 2.",
    events:
      "Restore both stores with the same ids. Program-2 adds ACME-3 on base log-1/1, which makes another list 2, and sends the session's own end. Program-1 sends list on its base log-1/2, then its whole list on that base.",
    wants:
      "The first answer is no_list and has no gap, and one open_start gap stands in the record. The whole list is stored and brings the gap.",
    calls:
      "Part 2: It does so for every `base` below the number in force, also where that one is an own end or a handover, before it asks whether a list counts.",
    play: async () => {
      const { service, clock, program } = bench();
      const first = await program.signIn();
      const { log, records } = service.moment();
      const { list: base } = await program.stored({ start: false, base: first, add: [B] });
      service.restore({ log, records });
      const other = new Program(service, clock, "program-2");
      const { list } = await other.stored({ base: first, add: [C] });
      await other.end(list.list_id);
      expect(await program.list({ base })).toEqual({ status: "no_list" });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      expect(await program.stored({ whole: true, base, add: [A, B] })).toMatchObject({
        list: { list_seq: 4n, topics: [A, B] },
        gap: openLost(0),
      });
    },
  },
];

test.each(ORDERS)("$name", async ({ play }) => play());
