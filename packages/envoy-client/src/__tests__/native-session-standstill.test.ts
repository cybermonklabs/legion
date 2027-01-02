import { expect, test } from "bun:test";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  STORED,
  saveAll,
  session,
  withOptions,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { changed, hear, running, signIns } from "../../test/native/session-rights-bench";
import { heartbeatFence } from "../native/session";

const MINUTE = 60_000;
const silentSince = (rig: Rig, silent: "mail-silent" | "receipts-silent" = "mail-silent") =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === silent ? [act.notice.since] : []
  );
const lines = (rig: Rig) =>
  rig.acts.flatMap((act) => (act.kind === "line" ? [{ what: act.what, moves: act.moves }] : []));
const wait = (rig: Rig, retry_after_ms: number) =>
  answerTo(rig, rig.last("mail"), { refusal: { code: "unavailable", retry_after_ms } });

test("section 2: a session that waits for nothing has no alarm", () => {
  const rig = idle();
  saveAll(rig);
  expect(rig.at).toBeUndefined();
});

for (const kind of ["down", "rights"] as const)
  test(`rule 12: the host hears two minutes after ${kind === "down" ? "the connection broke" : "its rights changed"} that no new one stands`, () => {
    const rig = idle();
    saveAll(rig);
    rig
      .advance(1_000)
      .event(kind === "down" ? { kind } : { kind })
      .advance(2 * MINUTE + 999);
    expect(silentSince(rig)).toEqual([]);
    rig.advance(2 * MINUTE + 1_000);
    expect(silentSince(rig)).toEqual([1_000]);
    expect(lines(rig)).toEqual([{ what: "connection", moves: false }]);
  });

const T = "notifications.dispatch.ACME.issue.ACME-1";
const wishes = (rig: Rig, id: string, kind: "follow" | "unfollow") =>
  rig.event({ kind: "changes", changes: [{ id, topic: T, kind }] }).run();
const changesSilent = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === "changes-silent" ? [act.notice.since] : []
  );

test("rule 12: a read that is told to wait again and again is one pause in the log", () => {
  const rig = beat(idle(), known(1n));
  for (let now = 0; now <= 4 * MINUTE; now += 20_000) wait(rig.advance(now), 20_000);
  expect(silentSince(rig)).toEqual([0]);
  expect(lines(rig)).toEqual([{ what: "pause", moves: false }]);
});

test("rule 12: a read without an answer that is then told to wait stays one standstill in the log", () => {
  const rig = beat(idle(), known(1n)).advance(2 * MINUTE);
  expect(lines(rig)).toEqual([{ what: "answer", moves: false }]);
  wait(rig, 10 * MINUTE).advance(5 * MINUTE);
  expect(silentSince(rig)).toEqual([0]);
  expect(lines(rig)).toEqual([{ what: "answer", moves: false }]);
});

test("rule 12: a late bad_request to a receipt that another try has confirmed is no standstill", () => {
  const rig = new Rig().start().answer("mail", page());
  saveAll(rig);
  const older = rig.last("receipt");
  rig.advance(5_000);
  const newer = rig.last("receipt");
  expect(newer.call).toBeGreaterThan(older.call);
  answerTo(rig, older, {
    result: { mailbox_id: "m1", log_id: "l1", places: currentReceipt(rig).places },
  }).advance(15_000);
  answerTo(rig, newer, { refusal: { code: "bad_request" } }).advance(5 * MINUTE);
  expect(silentSince(rig)).toEqual([]);
});

const CLOSED = { code: "unavailable", retry_after_ms: 10 * MINUTE } as const;
test.each([
  ["the newest one has to wait", 3, 2, CLOSED],
  ["one that is not the newest has to wait", 3, 1, CLOSED],
  ["the newest one is called wrong", 3, 2, { code: "bad_request" }],
  ["the only other one is called wrong", 2, 1, { code: "bad_request" }],
] as const)(
  "rule 12: the page of an older read begins the silence anew, though %s",
  (_, count, nth, refusal) => {
    const rig = beat(idle(), known(3n));
    saveAll(rig);
    const before = rig.calls("mail").length - 1;
    rig.advance(5_000);
    if (count === 3) rig.advance(15_000);
    const tries = rig.calls("mail").slice(before);
    expect(tries).toHaveLength(count);
    const [older, refused] = [tries[0], tries[nth]];
    if (older === undefined || refused === undefined) throw new Error("no such try");
    answerTo(rig, refused, { refusal });
    answerTo(rig.advance(95_000), older, { result: page([copy(1)], 1n, { more: true }) });
    ack(rig.word("m1", "handled"));
    expect(messages(rig)).toEqual(["m1"]);
    rig.advance(95_000 + 2 * MINUTE - 1);
    expect(silentSince(rig)).toEqual([]);
    rig.advance(95_000 + 2 * MINUTE);
    expect(silentSince(rig)).toEqual([95_000]);
  }
);

test("rule 12: the answer to an older try of a sign-in leaves the silence of the mail as it is, also where the service has called the newest one wrong", () => {
  const rig = beat(idle(), { ...known(), log_id: "l2" });
  const older = rig.last("list");
  const newest = rig.advance(10_000).last("list");
  expect(newest.call).toBeGreaterThan(older.call);
  answerTo(rig, newest, { refusal: { code: "bad_request" } });
  const other = { ...list, log_id: "l3", list_seq: 7n };
  answerTo(rig.advance(95_000), older, {
    result: { status: "changed", context_id: "c", list: other },
  });
  saveAll(rig);
  rig.advance(2 * MINUTE - 1);
  expect(silentSince(rig)).toEqual([]);
  rig.advance(2 * MINUTE);
  expect(silentSince(rig)).toEqual([0]);
});

test("rule 12: a receipt that is answered with a lower place begins the silence anew, though the service has called the newest one wrong", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)], 2n));
  saveAll(rig);
  rig.word("m1", "handled");
  const older = rig.last("receipt");
  answerTo(rig.advance(5_000), rig.last("receipt"), { refusal: { code: "bad_request" } });
  expect(rig.last("receipt").call).toBeGreaterThan(older.call);
  const places = new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]);
  answerTo(rig.advance(50_000), older, { result: { mailbox_id: "m1", log_id: "l1", places } });
  rig.word("m2", "handled").advance(50_000 + 2 * MINUTE - 1);
  expect(silentSince(rig, "receipts-silent")).toEqual([]);
  expect(silentSince(rig.advance(50_000 + 2 * MINUTE), "receipts-silent")).toEqual([50_000]);
});

test("rule 12: a closed read that a live copy has spared is no standstill, also while a sign-in is owed", () => {
  const rig = beat(idle(), known(1n));
  saveAll(rig);
  wait(rig, 10 * MINUTE).advance(MINUTE);
  const lists = rig.calls("list").length;
  beat(rig, { ...known(1n), log_id: "l2" });
  expect(rig.calls("list")).toHaveLength(lists + 1);
  ack(comes(rig, copy(1)).word("m1", "handled"));
  expect(messages(rig)).toEqual(["m1"]);
  rig.advance(3 * MINUTE - 1);
  expect(silentSince(rig)).toEqual([]);
  rig.advance(3 * MINUTE);
  expect(silentSince(rig)).toEqual([MINUTE]);
});

test("rule 12: after its own word to stop the host hears of no standstill", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  saveAll(rig);
  rig.event({ kind: "close", withinMs: 10 * MINUTE }).advance(5 * MINUTE);
  expect(silentSince(rig)).toEqual([]);
  expect(lines(rig)).toEqual([]);
});

test("rule 12: a read that the service has called wrong is no standstill once its mail has come live", () => {
  const rig = beat(idle(), known(1n));
  saveAll(rig);
  for (const now of [5_000, 15_000, 35_000, 65_000, 90_000]) rig.advance(now);
  answerTo(rig.advance(110_000), rig.last("mail"), { refusal: { code: "bad_request" } });
  ack(comes(rig, copy(1)).word("m1", "handled"));
  rig.advance(10 * MINUTE);
  expect(silentSince(rig)).toEqual([]);
});

test("rule 12: the silence of such a read begins with the next mail that it owes", () => {
  const rig = beat(idle(), known(1n));
  saveAll(rig);
  answerTo(rig, rig.last("mail"), { refusal: { code: "bad_request" } });
  ack(comes(rig, copy(1)).word("m1", "handled"));
  beat(rig.advance(MINUTE), known(2n)).advance(3 * MINUTE - 1);
  expect(silentSince(rig)).toEqual([]);
  rig.advance(3 * MINUTE);
  expect(silentSince(rig)).toEqual([MINUTE]);
});

test.each([
  ["with the regular heartbeat", [{ regular: true, newest: 2n }]],
  [
    "behind it",
    [
      { regular: true, newest: 1n },
      { regular: false, newest: 2n },
    ],
  ],
  [
    "before it",
    [
      { regular: false, newest: 2n },
      { regular: true, newest: 2n },
    ],
  ],
] as const)(
  "rule 11: a wait that the service names for such a read holds the next one, where new mail shows %s",
  (_, beats) => {
    const rig = beat(idle(), known(1n));
    saveAll(rig);
    const older = rig.last("mail");
    answerTo(rig.advance(5_000), rig.last("mail"), { refusal: { code: "bad_request" } });
    ack(comes(rig, copy(1)).word("m1", "handled"));
    answerTo(rig, older, { refusal: { code: "unavailable", retry_after_ms: MINUTE } });
    const reads = rig.calls("mail").length;
    rig.advance(20_000);
    for (const { regular, newest } of beats) {
      const fence = heartbeatFence(rig.state, rig.now);
      if (regular) rig.event({ kind: "beat" }).run();
      rig.event({ kind: "heartbeat", fence, mail: known(newest) }).run();
    }
    expect(rig.advance(MINUTE + 4_999).calls("mail")).toHaveLength(reads);
    expect(rig.advance(MINUTE + 5_000).calls("mail")).toHaveLength(reads + 1);
  }
);

test("rule 12: the silence of the mail begins when a sign-in holds it, not with the topic change that waited before", () => {
  const rig = idle();
  saveAll(rig);
  wishes(rig, "a", "follow");
  answerTo(rig, rig.last("list"), { refusal: { code: "bad_request" } });
  beat(rig.advance(3 * MINUTE), { ...known(), log_id: "l2" });
  expect(silentSince(rig.advance(5 * MINUTE - 1))).toEqual([]);
  expect(silentSince(rig.advance(5 * MINUTE))).toEqual([3 * MINUTE]);
});

test("rule 12: it begins no sooner either where a new token was asked for before that", () => {
  const rig = hear(running(), 2n).answer("list", changed(2n));
  expect(signIns(rig)).toBe(1);
  hear(rig.advance(3 * MINUTE), 2n, { log_id: "l2" });
  expect(silentSince(rig.advance(5 * MINUTE - 1))).toEqual([]);
  expect(silentSince(rig.advance(5 * MINUTE))).toEqual([3 * MINUTE]);
});

test.each<[string, string, (host: SessionRecord, rig: Rig) => void]>([
  ["the host is asked for its topics", "after no_list", (host, rig) => host.untilAsked(rig)],
  ["the mark before that question is saved", "after no_list", () => {}],
])(
  "LO16, rule 12: the mail stands still while %s %s, and the host's answer alone ends no silence",
  (_what, _when, until) => {
    const host = new SessionRecord({ changes: [], isNew: false });
    const rig = host.start().answer("list", { status: "no_list", last_write: null });
    until(host, rig);
    rig.advance(2 * MINUTE - 1);
    expect(silentSince(rig)).toEqual([]);
    rig.advance(3 * MINUTE);
    expect(silentSince(rig)).toEqual([0]);
    expect(lines(rig)).toEqual([{ what: "host-list", moves: false }]);
    host.whole(rig, [{ id: "t", topic: T, kind: "follow" }]);
    host.saveAll(rig);
    const answers = () =>
      rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-answers").length;
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 4n, topics: [T] } });
    expect(answers()).toBe(0);
    rig.answer("mail", page([copy(1)]));
    expect([answers(), silentSince(rig)]).toEqual([1, [0]]);
  }
);

test("LO11, rule 12: while the host is asked for its topics and no sign-in is owed, the mail does not stand still", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: [T] };
  const rig = withOptions({ changes: [], isNew: false, savedList }).event({ kind: "up" }).run();
  saveAll(rig.answer("list", { ...STORED, list: { ...list, topics: [T] } }));
  rig.answer("mail", page([], 1n));
  ack(rig);
  beat(rig, { ...known(1n), list_seq: 0n });
  rig.answer("list", changed(0n, "c"));
  expect(rig.acts.some(({ kind }) => kind === "whole")).toBe(true);
  rig.advance(5 * MINUTE);
  expect(silentSince(rig)).toEqual([]);
});

test("RD8: the regular heartbeat lets a refused read go at once, also where new mail had shown before the refusal", () => {
  const rig = beat(idle(), known(1n));
  saveAll(rig);
  const read = rig.last("mail");
  beat(comes(rig, copy(1)), known(2n));
  answerTo(rig, read, { refusal: { code: "bad_request" } });
  const reads = rig.calls("mail").length;
  expect(beat(rig.advance(1_000), known(2n)).calls("mail")).toHaveLength(reads);
  const fence = heartbeatFence(rig.advance(2_000).state, rig.now);
  rig.event({ kind: "beat" }).run();
  rig.event({ kind: "heartbeat", fence, mail: known(2n) }).run();
  expect(rig.calls("mail")).toHaveLength(reads + 1);
});

test("rules 7 and 12: an end counts its two minutes from its own word, once the follow before it is answered", () => {
  const rig = idle();
  saveAll(rig);
  wishes(rig, "c1", "follow");
  wishes(rig.advance(119_000), "c2", "unfollow");
  const topics = [T];
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics }, added: topics });
  saveAll(rig);
  rig.advance(119_000 + 2 * MINUTE - 1);
  expect(changesSilent(rig)).toEqual([]);
  rig.advance(119_000 + 2 * MINUTE);
  expect(changesSilent(rig)).toEqual([119_000]);
});

test("rules 7 and 12: while the follow before it has no answer, the topic's two minutes count from that", () => {
  const rig = idle();
  saveAll(rig);
  wishes(rig, "c1", "follow");
  wishes(rig.advance(MINUTE), "c2", "unfollow").advance(2 * MINUTE);
  expect(changesSilent(rig)).toEqual([0]);
});

test("rule 12: a removal that answers only the newest follow of a topic ends no silence of the end before it", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: [T] };
  const rig = withOptions({ changes: [], isNew: false, savedList }).event({ kind: "up" }).run();
  saveAll(rig.answer("list", { ...STORED, list: { ...list, topics: [T] } }));
  wishes(rig, "c1", "unfollow").advance(2 * MINUTE);
  expect(changesSilent(rig)).toEqual([0]);
  const changes = [{ id: "c2", topic: T, kind: "follow", wasFollowed: true }] as const;
  rig.event({ kind: "changes", changes }).run();
  beat(rig, { ...known(), list_seq: 2n, taken_off: new Map([["project_removed", [T]]]) });
  expect(rig.state.follows.news[0]?.news.answered).toEqual(["c2"]);
  const answered = (): boolean =>
    rig.acts.some((act) => act.kind === "tell" && act.notice.kind === "changes-answered");
  expect(answered()).toBe(false);
  saveAll(rig);
  expect([...rig.state.follows.changes.values()].map(({ id }) => id)).toEqual(["c1"]);
  expect([answered(), changesSilent(rig)]).toEqual([false, [0]]);
});

test.each(["follow", "unfollow"] as const)(
  "rule 12: a wish to %s whose answer waits for its save alone has no alarm",
  (kind) => {
    const rig = idle();
    saveAll(rig);
    rig.event({ kind: "changes", changes: [{ id: "c1", topic: "T", kind }] }).run();
    expect(rig.at).toBeDefined();
    const topics = kind === "follow" ? ["T"] : [];
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics } });
    expect(rig.state.saving).toBeDefined();
    expect(rig.at).toBeUndefined();
  }
);
