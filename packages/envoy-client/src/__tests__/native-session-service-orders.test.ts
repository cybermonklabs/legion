import { expect, test } from "bun:test";
import { envelopeText } from "../../test/native/envelope-text";
import {
  A,
  at,
  B,
  bench,
  C,
  digest,
  gapName,
  HOUR,
  lost,
  openLost,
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
      for (const gap of gaps) service.hostSaved(SESSION, gap);
      await program.receipt({ mailbox_id: "mailbox-2", gaps });
      service.planLive(program.connection, "lost");
      store(1);
      service.loseCopy(SESSION, 1n);
      expect(await program.page()).toMatchObject({
        gaps: [openLost(0, 1, "mailbox-2")],
        copies: [],
        through: new Map([[SESSION, at(1, 2)]]),
      });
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
      for (const gap of [...joined, kept]) service.hostSaved(SESSION, gap);
      await program.receipt({ gaps: joined });
      expect(service.gaps(SESSION)).toHaveLength(32);
      await program.receipt({ gaps: [kept] });
      expect(service.gaps(SESSION)).toHaveLength(31);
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
    name: "a hidden later-kind copy has no live body, but its reduced name still comes on the page",
    start:
      "At time 1800000000000 the session follows topic ACME-1 at log-1 list 1 with rights to ACME alone; mailbox-1 is empty.",
    events:
      "Store message 1 with kind a_later_kind, project OTHER and body hidden-body, then deliver live frames and read the page.",
    wants:
      "No live frame leaks the hidden text. The page gives only the reduced newer-format name, and through is mailbox sequence 1/log-1 sequence 2.",
    calls:
      "Part 3: What the service itself cannot read it gives out by its name and `kind` alone: a stored copy of a `kind` that is newer than the service, or one whose body is damaged.",
    play: async () => {
      const { service, program, pass } = bench();
      await program.signIn();
      service.store(SESSION, {
        id: digest(1),
        body: "hidden-body",
        kind: "a_later_kind",
        project: "OTHER",
      });
      await pass(0);
      expect(program.live()).toEqual([]);
      expect(await program.page()).toMatchObject({
        copies: [{ kind: "newer_format", message_id: digest(1), word: "a_later_kind" }],
        through: new Map([[SESSION, at(1, 2)]]),
      });
    },
  },
  {
    name: "a gap entry without a log number keeps the log id of the number that it inherits",
    start:
      "At time 1800000000000 the session follows topic ACME-1 at log-1 list 1, then stores message 1 at mailbox-1 sequence 1/log-1 sequence 2.",
    events:
      "Restore that log snapshot under log-2, heartbeat to repair the list, append a mailbox gap without a log number, then read.",
    wants: "The page through is mailbox sequence 2 with the inherited pair log-1/2, never log-2/2.",
    calls:
      "Part 3, through: Behind a gap entry of fan-out `log_seq` is the `last_lost_log_seq` of that entry, or stays as it was if the entry has none.",
    play: async () => {
      const { service, program, store } = bench();
      await program.signIn();
      store(1);
      service.restore({ log: service.moment().log }, { log: "log-2" });
      await program.known();
      service.storeGap(SESSION);
      expect((await program.page()).through).toEqual(new Map([[SESSION, at(2, 2)]]));
    },
  },
  {
    name: "a change that names more than 64,000 bytes of topics is refused whatever becomes of them",
    start: "At time 1800000000000 the session follows topic ACME-1 at log-1 list 1.",
    events:
      "Send a non-whole change adding 70 topics, each notifications.dispatch.<decimal index>- followed by 1000 x characters, and deny each topic with no_right.",
    wants:
      "The whole call is list_too_large, not stored with 70 refusals. List 1 and its original topic remain unchanged.",
    calls:
      "Part 2, Refusal of the whole call: A request that names more topics than that is refused in the same way.",
    play: async () => {
      const { service, program } = bench();
      const base = await program.signIn();
      const names = Array.from(
        { length: 70 },
        (_, n) => `notifications.dispatch.${n}-${"x".repeat(1_000)}`
      );
      for (const name of names) service.topic(name, { refused: "no_right" });
      expect(await program.list({ start: false, base, add: names })).toEqual({
        code: "list_too_large",
      });
      expect(service.list(SESSION)).toMatchObject({ list_seq: 1n, topics: [A] });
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
    name: "every list that is written says what its own topics leave out, and a refused topic is not followed",
    start:
      "At time 1800000000000 topic ACME-1 omits private_projects and is followed at list 1. A second independent session-service state follows ACME-1 and ACME-2 at list 1.",
    events:
      "Close ACME-1 as private_project and heartbeat in the first state. In the second state deny ACME-2 as no_right and request adding ACME-2 again on list 1.",
    wants:
      "The first list has no topics or leaves_out, with ACME-1 taken off. The second follows only ACME-1 and refuses ACME-2; no topic is both followed and refused.",
    calls:
      'Part 2: `leaves_out` says what a followed topic does not bring, as `{"topic":"…","what":["…"]}`, for each topic of the list that leaves something out.',
    play: async () => {
      const { service, program } = bench();
      service.topic(A, { leaves_out: ["private_projects"] });
      const first = await program.signIn();
      expect(first.leaves_out).toEqual([{ topic: A, what: ["private_projects"] }]);
      service.topic(A, { refused: "private_project" });
      expect((await program.known()).taken_off).toEqual(new Map([["private_project", [A]]]));
      expect(service.list(SESSION)).toMatchObject({ topics: [], leaves_out: [] });
      const other = bench();
      const base = await other.program.signIn([A, B]);
      other.service.topic(B, { refused: "no_right" });
      expect(await other.program.stored({ start: false, base, add: [B] })).toMatchObject({
        list: { topics: [A] },
        refused: [{ topic: B, reason: "no_right" }],
      });
    },
  },
  {
    name: "a stored origin and publisher reach the session in a page and live",
    start:
      "At time 1800000000000 the session follows topic ACME-1 at log-1 list 1 and has read its empty first page from mailbox-1.",
    events:
      "Store message 1 with publisher daemon and origin notifications.legion.acme.input.v1.01a2a80a-e8ad-7241-9081-1218b905fe00.instruction; deliver its live frame and read its page.",
    wants:
      "The live copy and the page copy preserve that exact daemon origin and publisher instead of inventing a dispatch origin.",
    calls:
      "Part 3: The body of a live copy is a JSON object with the other fields of a page's copy, under the same names: `first_at`, `publication_digest`, `publisher`, `mention_dedupe_keys`, `origin_subject`, `origin_project` and `body`.",
    play: async () => {
      const { service, program, pass } = bench();
      await program.signIn();
      await program.page();
      const origin_subject = `notifications.legion.acme.input.v1.${SESSION}.instruction`;
      const about = { origin_subject, publisher: "daemon" };
      service.store(SESSION, { id: digest(1), body: envelopeText("m1"), ...about });
      await pass(0);
      expect(program.live()).toMatchObject([about]);
      expect((await program.page()).copies).toMatchObject([about]);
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
    name: "a log restored with the same list is written again under the new log id",
    start:
      "At time 1800000000000 log-1 and records-1 contain the same finished ACME-1 list at number 1, with identical write id and count.",
    events:
      "Restore that exact log snapshot as log-2, heartbeat with mail, ask list with null base, then sign in on the list returned under log-2.",
    wants:
      "The heartbeat and changed list name log-2 list 2, and the sign-in stores log-2 list 3. No answer keeps returning a log-1 list.",
    calls:
      "Part 2: After a loss of the log alone, the service still has the list: it writes its own copy back into the log.",
    play: async () => {
      const { service, program } = bench();
      await program.signIn();
      service.restore({ log: service.moment().log }, { log: "log-2" });
      expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 2n });
      expect(await program.list()).toMatchObject({
        status: "changed",
        list: { log_id: "log-2", list_seq: 2n, topics: [A] },
      });
      expect(await program.stored({ base: { log_id: "log-2", list_seq: 2n } })).toMatchObject({
        list: { log_id: "log-2", list_seq: 3n },
      });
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
      service.hostSaved(SESSION, gapName(openLost(0)));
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
      for (const gap of first.gaps) service.hostSaved(SESSION, gap);
      await program.receipt({ gaps: first.gaps });
      await pass(1_000);
      service.findCopy(SESSION, 1n);
      expect((await program.page()).copies).toMatchObject([{ seq: 1n }]);
      await pass(1_000);
      service.loseCopy(SESSION, 1n);
      expect((await program.page()).gaps).toEqual([openLost(2_000, 1)]);
    },
  },
];

test.each(ORDERS)("$name", async ({ play }) => play());
