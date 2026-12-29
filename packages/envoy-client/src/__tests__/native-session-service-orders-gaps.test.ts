import { expect, test } from "bun:test";
import {
  A,
  at,
  bench,
  HOUR,
  lost,
  openLost,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

/** @internal The table of `native-session-service-orders.test.ts`, for the gaps in a session's record. */
const ORDERS = [
  {
    name: "a copy lost after a confirmed restore gap has a gap of its own",
    start:
      "At time 1800000000000, log-1 and records-1 hold session 01a2a80a-e8ad-7241-9081-1218b905fe00 following notifications.dispatch.ACME-1.> at list 1; mailbox-1 is empty.",
    events:
      "Restore the empty mailbox as mailbox-2; read and confirm its unnumbered gap. At the same time store message 1 at mailbox sequence 1/log-1 sequence 2, lose its live copy, then lose the stored copy and read again.",
    wants:
      "The mailbox restore gap has since 72 hours before the restore without open_start; after confirming it, the lost copy has a separate gap naming mailbox-2 sequence 1 with since 72 hours before the gap and open_start true, no copies, and through sequence 1/log-1 sequence 2.",
    calls:
      "Part 3, gaps: Each loss is a gap of its own, also where an older one of the same mailbox is still open: a receipt ends the one that it names, and none is shown twice.",
    play: async () => {
      const { service, program, store } = bench();
      await program.signIn();
      service.restore({ mailboxes: service.moment().mailboxes }, { mailboxes: "mailbox-2" });
      const { gaps } = await program.page();
      expect(gaps).toEqual([lost(-72 * HOUR, undefined, "mailbox-2")]);
      await program.receipt({ mailbox_id: "mailbox-2", gaps });
      service.planLive(program.connection, "lost");
      store(1);
      service.loseCopy(SESSION, 1n);
      expect(await program.page()).toEqual(
        expect.objectContaining({
          gaps: [openLost(0, 1, "mailbox-2")],
          copies: [],
          through: new Map([[SESSION, at(1, 2)]]),
        })
      );
    },
  },
  {
    name: "open gaps keep distinct names when the newest two are joined",
    start:
      "At time 1800000000000 the session follows notifications.dispatch.ACME-1.> at log-1 list 1, with no open gaps in records-1 or copies in mailbox-1.",
    events:
      "At that same time note 33 unnumbered losses for mailbox-1, retaining the names of the 31st and 32nd open gaps and the pre-join 33rd name. Read the page, send a receipt naming the 32nd and pre-join 33rd names, then send one naming the 31st.",
    wants:
      "After joining there are 32 distinct open names, and the joined gap steps down below the open names so it takes neither joined name: confirming the 32nd and pre-join 33rd ends nothing and leaves 32 open, while confirming the 31st leaves 31.",
    calls:
      "Part 3, gaps: Only where a 33rd comes, the service joins the two `lost` ones of one mailbox that it noted last: the joined one has a `since` one millisecond before the earlier one, the higher `last_lost`, also if only one of the two has one, and `open_start` if one of them has it.",
    play: async () => {
      const { service, program } = bench();
      await program.signIn();
      const noted = Array.from({ length: 33 }, () => service.noteGap(SESSION));
      expect(new Set(service.gaps(SESSION).map(({ since }) => since)).size).toBe(32);
      const kept = noted[30];
      const thirtySecond = noted[31];
      if (kept === undefined || thirtySecond === undefined) throw new Error("missing noted gaps");
      expect(noted[32]).toEqual(lost(-1));
      const joined = [thirtySecond, lost(32)];
      await program.page();
      await program.receipt({ gaps: joined });
      expect(service.gaps(SESSION)).toHaveLength(32);
      await program.receipt({ gaps: [kept] });
      expect(service.gaps(SESSION)).toHaveLength(31);
    },
  },
  {
    name: "a 33rd gap that can join no other is not written, and the calls that need it wait",
    start:
      "At time 1800000000000 the session follows ACME-1 at log-1 list 1. The mailboxes are restored 32 times, each time under a new identity, with a heartbeat after each.",
    events:
      "Restore the mailboxes once more under a new identity. Send a heartbeat and a list on base null. Then restore the mailboxes under the 32nd identity again and send a heartbeat.",
    wants:
      "The record holds the 32 gaps of 32 mailboxes and stays as it is. The heartbeat's mail part is unknown for 1000 milliseconds while the presence stands, and the list hears unavailable. Under the 32nd identity the answer is known again.",
    calls:
      "Part 3, gaps: A record holds at most 32 gaps. Only where a 33rd comes, the service joins the two `lost` ones of one mailbox that it noted last. Part 1, state: `unknown` where it cannot note a gap.",
    play: async () => {
      const { service, program } = bench();
      await program.signIn();
      const { mailboxes } = service.moment();
      const restore = (number: number) =>
        service.restore({ mailboxes }, { mailboxes: `mailbox-${number}` });
      for (let number = 2; number <= 33; number += 1) {
        restore(number);
        expect(await program.known()).toMatchObject({ gaps: true });
      }
      const full = service.gaps(SESSION);
      expect(new Set(full.map(({ mailbox_id }) => mailbox_id)).size).toBe(32);
      restore(34);
      expect(await program.beat()).toMatchObject({
        presence: "stands",
        mail: { state: "unknown", retry_after_ms: 1_000 },
      });
      expect(await program.list()).toEqual(TRY_AGAIN);
      expect(service.gaps(SESSION)).toEqual(full);
      restore(33);
      expect(await program.known()).toMatchObject({ mailbox_id: "mailbox-33", gaps: true });
      expect(service.gaps(SESSION)).toEqual(full);
    },
  },
  {
    name: "a recovery that cannot write its gap keeps the proof that the record is missing",
    start:
      "Save empty records-1 at time 1800000000000, then sign in with topic ACME-1 at log-1 list 1.",
    events:
      "Restore the empty records snapshot as records-2, retaining log-1 and mailbox-1. Forbid gap writes and heartbeat with mail; then allow gap writes and heartbeat with mail again.",
    wants:
      "The first mail part is unknown for 1000 milliseconds. The next is known with gaps and replaces_wanted true, and one unnumbered loss is stored with since 72 hours before time 1800000000000 and open_start true.",
    calls:
      "Part 2, How the session's record is stored: A new one goes in with the gap that it causes, in one write.",
    play: async () => {
      const { service, program } = bench();
      const { records } = service.moment();
      await program.signIn();
      service.restore({ records }, { records: "records-2" });
      service.settings.canNoteGaps = false;
      expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
      service.settings.canNoteGaps = true;
      expect(await program.known()).toMatchObject({ gaps: true, replaces_wanted: true });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
    },
  },
  {
    name: "a copy found between two losses gets a separate gap for its second loss",
    start:
      "At time 1800000000000 log-1 list 1 follows ACME-1 and message 1 stands at mailbox-1 sequence 1/log-1 sequence 2, with place zero.",
    events:
      "Lose copy 1, read and confirm its gap without moving the place. After 1000 milliseconds find and read copy 1; after 1000 more lose copy 1 again and read.",
    wants:
      "The first gap names sequence 1 with since 72 hours before time 1800000000000 and open_start true; the second names that sequence with since 72 hours before 1800000002000 and open_start true. The old receipt confirms no later loss.",
    calls:
      "Part 3, gaps: Each loss is a gap of its own, also where an older one of the same mailbox is still open: a receipt ends the one that it names, and none is shown twice.",
    play: async () => {
      const { service, program, store, pass } = bench();
      await program.signIn();
      store(1);
      service.loseCopy(SESSION, 1n);
      const first = await program.page();
      expect(first.gaps).toEqual([openLost(0, 1)]);
      await program.receipt({ gaps: first.gaps });
      await pass(1_000);
      service.findCopy(SESSION, 1n);
      expect((await program.page()).copies).toMatchObject([{ seq: 1n }]);
      await pass(1_000);
      service.loseCopy(SESSION, 1n);
      expect((await program.page()).gaps).toEqual([openLost(2_000, 1)]);
    },
  },
  {
    name: "an implausible start base notes one lost gap before answering changed",
    start:
      "At time 1800000000000 log-1 list 1 follows ACME-1, records-1 has no open gap, and mailbox-1 is empty.",
    events:
      "Send start true, whole false and base log-1/1000002 twice. Read a page and confirm the loss, advance one millisecond, and send that implausible start once more.",
    wants:
      "Each answer is changed with list 1. The repeated start reuses the one open_start loss starting 72 hours before time 1800000000000; after its confirmation the later start creates a new open_start loss starting 72 hours before 1800000000001.",
    calls:
      "Part 2, calls version 58, base: At a call with `start` and without `whole` a gap is noted then, unless the record holds an open `lost` gap already.",
    play: async () => {
      const { service, program, pass } = bench();
      await program.signIn();
      const base = { log_id: "log-1", list_seq: 1_000_002n };
      expect(await program.list({ base })).toMatchObject({
        status: "changed",
        list: { list_seq: 1n },
      });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      await program.list({ base });
      expect(service.gaps(SESSION)).toEqual([openLost(0)]);
      await program.page();
      await program.receipt({ gaps: [openLost(0)] });
      await pass(1);
      await program.list({ base });
      expect(service.gaps(SESSION)).toEqual([openLost(1)]);
    },
  },
  {
    name: "noting another gap cannot restate a session after its records were lost",
    start:
      "At time 1800000000000 save empty records-1, then sign in following ACME-1 at log-1 list 1.",
    events:
      "Restore the empty records as records-2, note a loss before any call recovers the record, and heartbeat with mail. Then sign in on log-1/1 and heartbeat again.",
    wants:
      "The first heartbeat has gaps and replaces_wanted true. Only the session's successful start clears replaces_wanted; noting a gap cannot do it.",
    calls:
      "Part 2, stated_records_id: A receipt, a renewal and our own write of `unfinished` keep it.",
    play: async () => {
      const { service, program } = bench();
      const { records } = service.moment();
      await program.signIn();
      service.restore({ records }, { records: "records-2" });
      service.noteGap(SESSION);
      expect(await program.known()).toMatchObject({ gaps: true, replaces_wanted: true });
      expect(await program.stored({ base: { log_id: "log-1", list_seq: 1n } })).toMatchObject({
        list: { topics: [A] },
      });
      expect((await program.known()).replaces_wanted).toBe(false);
    },
  },
];

test.each(ORDERS)("$name", async ({ play }) => play());
