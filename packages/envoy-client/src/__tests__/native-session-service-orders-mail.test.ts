import { expect, test } from "bun:test";
import { envelopeText } from "../../test/native/envelope-text";
import { A, at, B, bench, digest, SESSION } from "../../test/native/session-mail/bench";

/** @internal The table of `native-session-service-orders.test.ts`, for copies, gap entries and what one list says. */
const ORDERS = [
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
      const { copies, through } = await program.page();
      expect(copies).toMatchObject([
        { kind: "newer_format", message_id: digest(1), word: "a_later_kind" },
      ]);
      expect(through).toEqual(new Map([[SESSION, at(1, 2)]]));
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
    name: "a change that names more than 64,000 bytes of topics in one field is refused whatever becomes of them",
    start: "At time 1800000000000 the session follows topic ACME-1 at log-1 list 1.",
    events:
      "Deny 70 topics with no_right, each notifications.dispatch.<decimal index>- followed by 1000 x characters. Send a non-whole change with all 70 in add, then one with the first 40 in each of add, remove and saved.",
    wants:
      "The first call is list_too_large, not stored with 70 refusals, and list 1 with its topic remains. The second is stored as list 2 with 40 refusals: no field alone has more than 64,000 bytes, although the three together do.",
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
      const some = names.slice(0, 40);
      const three = { start: false, base, add: some, remove: some, saved: some };
      const { list, refused } = await program.stored(three);
      expect(list).toMatchObject({ list_seq: 2n, topics: [A] });
      expect(refused).toHaveLength(40);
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
];

test.each(ORDERS)("$name", async ({ play }) => play());
