import { expect, test } from "bun:test";
import { copy, known, page, type Rig, under } from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { changed, hear, signedIn, stored, third } from "../../test/native/session-rights-bench";
import { heartbeatFence } from "../native/session";

const at = (hour: number, minute = 0, second = 0) => ((hour * 60 + minute) * 60 + second) * 1_000;
const lacks = { projects: ["ACME"], others: true };
const foreign = (seq: bigint) => ({ ...changed(seq), lacks });
const ours = (seq: bigint) => ({ ...changed(seq, under.context_id), lacks });
const savedList = { at: { logId: "l1", listSeq: 1n }, topics: [] };
const LOST = "mail of the last 72 hours";

/** A message is handled after a heartbeat of `sentAt` that found list `list_seq` in force, and one write saves both. */
function confirmAndHandle(host: SessionRecord, rig: Rig, sentAt: number, list_seq: bigint) {
  const fence = heartbeatFence(rig.state, sentAt);
  rig.advance(sentAt + 1_000);
  rig.event({ kind: "heartbeat", fence, mail: { ...known(), list_seq } }).run();
  const live = { mailbox_id: "m1", copy: copy(1, { list_seq }) };
  rig.event({ kind: "live", own: true, live }).run();
  host.handle(rig, "m1");
}

test.each([
  ["FO26.10: the last confirmation", { confirmed: at(9), recordLostAt: at(8) }, `${at(9)}`],
  [
    "FO26.11: the time at which the record was found lost",
    { recordLostAt: at(8) },
    `${at(8)} or earlier`,
  ],
  [
    "FO26.12: the first connection of this session",
    { first: { at: at(7), isUncertain: false } },
    `${at(7)}`,
  ],
])("%s bounds a loss, and never the start of the program", (_what, bound, from) => {
  const host = Object.assign(new SessionRecord({ changes: [], isNew: false, savedList }), bound);
  host.saveAll(host.start(at(10)).answer("list", ours(3n)));
  expect(host.show()).toEqual([`ACME from ${from} to ${at(10)}`, `mail from ${from} to ${at(10)}`]);
});

test("FO26.14: neither the time of the first stored list nor a restart narrows the first bound", () => {
  const host = new SessionRecord({ changes: [], isNew: true });
  const first = host.open(at(10), true);
  first.advance(at(10, 0, 5)).answer("list", stored(2n));
  host.saveAll(first);
  hear(first.advance(at(10, 10)), 3n).answer("list", ours(3n));
  const save = first.acts.filter((act) => act.kind === "save").at(-1);
  expect(save?.kind === "save" && save.news.notices).toEqual([
    { kind: "project-back", project: "ACME", since: at(10), until: at(10, 10) },
    { kind: "mail-may-be-missing", since: at(10), until: at(10, 10) },
  ]);
  host.saveAll(host.start(at(10, 20)).answer("list", ours(3n)));
  expect(host.show()).toEqual([
    `ACME from ${at(10)} to ${at(10, 20)}`,
    `mail from ${at(10)} to ${at(10, 20)}`,
  ]);
});

test("FO26.16: a host that cannot save the first bound opens no mail, and the bound is the time that it saved", () => {
  const host = new SessionRecord({ changes: [], isNew: true });
  host.canWrite = false;
  expect(() => host.open(at(10), true)).toThrow("no write");
  host.canWrite = true;
  host.saveAll(host.open(at(10, 1), true).answer("list", ours(3n)));
  expect(host.show()[0]).toBe(`ACME from ${at(10, 1)} to ${at(10, 1)}`);
});

test("FO26: a confirmation of the very millisecond at which the record was found lost proves nothing", () => {
  const host = new SessionRecord({ changes: [], isNew: false, savedList });
  host.lose(at(10));
  const rig = host.start(at(10)).answer("list", stored(2n));
  host.saveAll(rig);
  host.show();
  rig.answer("mail", page());
  confirmAndHandle(host, rig, at(10), 2n);
  expect(host.confirmed).toBe(at(10));
  hear(rig.advance(at(10, 30)), 3n).answer("list", ours(3n));
  host.saveAll(rig);
  expect(host.show()).toEqual([
    `ACME from ${at(10)} or earlier to ${at(10, 30)}`,
    `mail from ${at(10)} or earlier to ${at(10, 30)}`,
  ]);
});

for (const [who, begin, from] of [
  [
    "a host that lost its record",
    (host: SessionRecord) => {
      host.lose(at(10));
      return host.start(at(10));
    },
    `${at(10)} or earlier`,
  ],
  [
    "a session that was there before its mail was first opened",
    (host: SessionRecord) => host.open(at(10), false),
    `${at(10)} or earlier`,
  ],
  [
    "a new session",
    (host: SessionRecord) => {
      host.options = { ...host.options, isNew: true };
      return host.open(at(10), true);
    },
    `${at(10)}`,
  ],
] as const)
  test.each(["changed", "no_list"])(
    `FO26: ${who} hears of a loss by %s, and "from ${from}" outlives a confirmation, a notice and a restart`,
    (heard) => {
      const host = new SessionRecord({ changes: [], isNew: false, projectRecord: "{broken" });
      let rig = begin(host);
      if (heard === "no_list") {
        rig.answer("list", { status: "no_list", lacks });
        host.whole(rig, []);
      }
      rig.answer("list", heard === "changed" ? foreign(2n) : changed(2n));
      host.saveAll(rig);
      const narrower = { context_id: third, rights: { ...under.rights, projects: ["OPS"] } };
      rig.event({ kind: "rights", under: narrower }).event({ kind: "up", under: narrower }).run();
      signedIn(rig).answer("list", stored(3n)).answer("mail", page());
      host.saveAll(rig);
      confirmAndHandle(host, rig, at(10, 30), 3n);
      expect(host.confirmed).toBe(at(10, 30));
      expect(host.show()).toEqual([LOST, `mail from ${from} to ${at(10)}`]);
      rig = host.start(at(11)).answer("list", stored(4n));
      host.saveAll(rig);
      expect(host.show()).toEqual([`ACME from ${from} to ${at(11)}`]);
      hear(rig.advance(at(12)), 5n).answer("list", ours(5n));
      host.saveAll(rig);
      expect(host.show()[0]).toBe(`ACME from ${at(10, 30)} to ${at(12)}`);
    }
  );
