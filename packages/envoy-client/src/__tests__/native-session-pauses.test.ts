import { expect, test } from "bun:test";
import type { SessionCallRefusal } from "@legion/contracts/envoy-native";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  idle,
  known,
  list,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
} from "../../test/native/session-bench";
import { heartbeatFence, openCalls } from "../native/session";

const T = "notifications.dispatch.ACME.issue.ACME-1";
const refusal = (code: string, rest: Partial<SessionCallRefusal> = {}) => ({
  refusal: { code, ...rest },
});
const UNFIT = { kind: "tell", notice: { kind: "call-unfit", call: "list" } } as const;
const changes = (rig: Rig, id: string, kind: "follow" | "unfollow" = "follow") =>
  rig.event({ kind: "changes", changes: [{ id, topic: T, kind }] }).run();

class Overtaken {
  readonly rig: Rig;
  #seq = 1n;

  constructor() {
    this.rig = idle();
    saveAll(this.rig);
    changes(this.rig, "c1");
  }

  get lists(): number {
    return this.rig.calls("list").length;
  }

  changed(): this {
    this.#seq += 1n;
    const result = { status: "changed", context_id: "c", list: { ...list, list_seq: this.#seq } };
    answerTo(this.rig, this.rig.last("list"), { result });
    saveAll(this.rig);
    return this;
  }

  signsIn(at: number): this {
    beat(this.rig, { ...known(), list_seq: this.#seq, replaces_wanted: true }).advance(at);
    expect(this.rig.last("list").request.request).toMatchObject({ start: true });
    this.#seq += 1n;
    this.rig.answer("list", { ...STORED, list: { ...list, list_seq: this.#seq } });
    saveAll(this.rig);
    return this;
  }
}

test("rule 7: a sign-in that is stored between two tries does not begin their pauses anew", () => {
  const one = new Overtaken().changed().changed().signsIn(5_000);
  const { lists } = one.changed();
  expect(one.rig.advance(14_999).calls("list")).toHaveLength(lists);
  expect(one.rig.advance(15_000).calls("list")).toHaveLength(lists + 1);
});

test("rule 7: the pauses begin anew once the change itself is stored", () => {
  const { rig } = new Overtaken().changed().changed();
  changes(rig.advance(5_000), "c2", "unfollow");
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 9n, topics: [T] } });
  saveAll(rig);
  const lists = rig.calls("list").length;
  const result = {
    status: "changed",
    context_id: "c",
    list: { ...list, list_seq: 10n, topics: [T] },
  };
  answerTo(rig, rig.last("list"), { result });
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test("rule 7: a sign-in goes again at once after its first changed, also where a question about another list has heard changed before", () => {
  const rig = idle();
  saveAll(rig);
  beat(rig, { ...known(), list_seq: 2n });
  const [question, ...signIns] = [1n, 2n, 3n].map((list_seq) => {
    const { request } = rig.last("list");
    const other = { ...list, log_id: "l2", list_seq };
    rig.answer("list", { status: "changed", context_id: "c", list: other });
    saveAll(rig);
    return { request, lists: rig.calls("list").length };
  });
  expect(question?.request).toMatchObject({ request: { start: false } });
  expect(signIns).toMatchObject([
    { request: { request: { start: true } }, lists: 4 },
    { request: { request: { start: true } }, lists: 4 },
  ]);
  expect(rig.advance(4_999).calls("list")).toHaveLength(4);
  expect(rig.advance(5_000).calls("list")).toHaveLength(5);
});

const SIGN_INS = [
  { why: "another log", beatOf: { log_id: "l2" } },
  { why: "the names of replaced sessions", beatOf: { replaces_wanted: true } },
];

function replaced(beatOf: Partial<ReturnType<typeof known>>) {
  const rig = idle();
  saveAll(rig);
  const old = changes(rig, "c1").last("list");
  beat(rig, { ...known(), ...beatOf }).advance(10_000);
  const fresh = rig.last("list");
  expect(fresh.call).toBeGreaterThan(old.call);
  return { rig, old, fresh, log_id: beatOf.log_id ?? "l1" };
}

test.each(SIGN_INS)(
  "rule 11, FO14: a late bad_request to a list that a sign-in for $why has replaced is told once, and holds up nothing",
  ({ beatOf }) => {
    const { rig, old, fresh, log_id } = replaced(beatOf);
    const before = rig.acts.length;
    answerTo(rig, old, refusal("bad_request"));
    expect(rig.acts.slice(before)).toEqual([UNFIT]);
    answerTo(rig, fresh, { result: { ...STORED, list: { ...list, log_id, list_seq: 5n } } });
    saveAll(rig);
    expect(rig.last("list").call).toBeGreaterThan(fresh.call);
    expect(rig.last("list").request.request).toMatchObject({ add: [T] });
  }
);

for (const how of ["a heartbeat", "a live copy"] as const)
  test(`rule 11: a bad_request to a sign-in that ${how} of another log has overtaken is told once, and the new one goes after its pause`, () => {
    const rig = idle().event({ kind: "rights" }).event({ kind: "up" }).run();
    const old = rig.last("list");
    expect(old.request.request).toMatchObject({ start: false, add: [] });
    if (how === "a heartbeat") beat(rig, { ...known(), log_id: "l2" });
    else comes(rig, copy(1, { log_id: "l2" }));
    expect(rig.last("list").call).toBe(old.call);
    const before = rig.acts.length;
    answerTo(rig, old, refusal("bad_request"));
    expect(rig.acts.slice(before)).toEqual([UNFIT]);
    const sent = rig.calls("list").length;
    expect(rig.advance(9_999).calls("list")).toHaveLength(sent);
    expect(rig.advance(10_000).calls("list")).toHaveLength(sent + 1);
    expect(rig.last("list").request.request).toMatchObject({ start: true });
  });

test("rule 11: a bad_request to a sign-in lets the one go that the no_list of a read has asked for since", () => {
  const rig = beat(idle(), known(1n));
  const read = rig.last("mail");
  const old = beat(rig, { ...known(1n), log_id: "l2" }).last("list");
  expect(old.request.request).toMatchObject({ start: true });
  answerTo(rig, read, refusal("no_list"));
  answerTo(rig, old, refusal("bad_request"));
  expect(rig.acts.filter(({ kind }) => kind === "tell")).toEqual([UNFIT]);
  expect(rig.advance(10_000).last("list").call).toBeGreaterThan(old.call);
});

test.each(SIGN_INS)(
  "rule 11: a wait that the service names for a list that a sign-in for $why has replaced holds the sign-in's repeat",
  ({ beatOf }) => {
    const { rig, old, fresh } = replaced(beatOf);
    answerTo(rig, old, refusal("unavailable", { retry_after_ms: 40_000 }));
    expect(rig.advance(49_999).last("list").call).toBe(fresh.call);
    expect(rig.advance(50_000).last("list").call).toBeGreaterThan(fresh.call);
  }
);

test("rule 11: where list says stored and mail says no_list, both go again with growing pauses, until a page comes", () => {
  const rig = new Rig().event({ kind: "up" }).run().answer("list", STORED);
  saveAll(rig);
  const sent: number[] = [];
  const goesRound = (): void => {
    answerTo(rig, rig.last("mail"), refusal("no_list"));
    rig.answer("list", { status: "no_list", last_write: null });
    saveAll(rig);
    rig.event({ kind: "whole", words: [] }).run();
    saveAll(rig);
    rig.answer("list", STORED);
    saveAll(rig);
  };
  let reads = 1;
  for (let round = 0; round < 6; round += 1) {
    goesRound();
    while (rig.calls("mail").length === reads) rig.advance(rig.at ?? Infinity);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    reads += 1;
    sent.push(rig.now);
  }
  expect(sent).toEqual([0, 10_000, 30_000, 60_000, 90_000, 120_000]);
  rig.answer("mail", page());
  ack(rig);
  beat(rig, known(1n));
  reads = rig.calls("mail").length;
  goesRound();
  expect(rig.calls("mail")).toHaveLength(reads + 1);
});

test("RD10: only the first answer to a refusal counts, also where it names another mailbox", () => {
  const rig = idle();
  saveAll(rig);
  beat(rig, { ...known(), mailbox_id: "m2" });
  rig.answer("mail", page([copy(1)], 1n, { mailbox_id: "m2" })).word("m1", "never");
  const refused = rig.last("refuse");
  answerTo(rig, refused, refusal("other_mailbox", { mailbox_id: "m1" }));
  expect(openCalls(rig.state).has(refused.call)).toBe(false);
  const receipts = rig.calls("receipt").length;
  answerTo(rig, refused, { result: { status: "refused" } });
  expect(rig.calls("receipt")).toHaveLength(receipts);
  expect(rig.state.refusals.pending.has("m1")).toBe(true);
});

test.each([
  ["m1", "before it"],
  ["m2", "before it"],
  ["m1", "after it"],
  ["m2", "after it"],
])(
  "rule 11: the wait that the service names for a refusal outlives a word on another mailbox, and the page of %s, where it comes %s",
  (mailbox_id, order) => {
    const rig = idle();
    saveAll(rig);
    comes(rig, copy(1)).word("m1", "never");
    const wait = refusal("unavailable", { retry_after_ms: 30_000 });
    const refused = rig.last("refuse");
    if (order === "before it") answerTo(rig, refused, wait).advance(100);
    beat(rig, { ...known(), mailbox_id: "m2" });
    if (order === "after it") answerTo(rig, refused, wait).advance(100);
    rig.answer("mail", page([copy(1)], 1n, { mailbox_id }));
    const sent = rig.calls("refuse").length;
    expect(rig.advance(29_999).calls("refuse")).toHaveLength(sent);
    expect(rig.advance(30_000).calls("refuse")).toHaveLength(sent + 1);
    expect(rig.last("refuse").request.request).toMatchObject({ mailbox_id, seq: 1n });
  }
);

test("LV12: an answer to a refusal of the mailbox before does not finish its message in the new one", () => {
  const rig = idle();
  saveAll(rig);
  comes(rig, copy(1)).word("m1", "never");
  const old = rig.last("refuse");
  beat(rig, { ...known(), mailbox_id: "m2" });
  rig.answer("mail", page([], 0n, { mailbox_id: "m2" }));
  answerTo(rig, old, { result: { status: "refused" } });
  comes(rig, copy(1), "m2");
  expect(rig.last("refuse").call).toBeGreaterThan(old.call);
  expect(rig.last("refuse").request.request).toMatchObject({ mailbox_id: "m2", seq: 1n });
});

function twoWaits() {
  const rig = idle();
  saveAll(rig);
  const first = beat(rig, { ...known(), mailbox_id: "m2" }).last("mail");
  const second = rig.advance(5_000).last("mail");
  const waits = (retry_after_ms: number) => ({
    result: page([], 0n, { mailbox_id: "m2", retry_after_ms }),
  });
  answerTo(rig, first, waits(60_000));
  const between = heartbeatFence(rig.state, rig.now);
  answerTo(rig.advance(6_000), second, waits(30_000)).advance(7_000);
  return { rig, between, reads: rig.calls("mail").length };
}
const naming = (mailbox_id: string) => ({ ...known(), mailbox_id });

test("rule 11: a heartbeat from between two pages ends the wait of the first alone", () => {
  const { rig, between, reads } = twoWaits();
  rig.event({ kind: "heartbeat", fence: between, mail: naming("m1") }).run();
  expect(rig.advance(35_999).calls("mail")).toHaveLength(reads);
  expect(rig.advance(36_000).calls("mail")).toHaveLength(reads + 1);
});

test("rule 11: a heartbeat from after both pages ends both waits, and without one the longer counts", () => {
  const { rig, reads } = twoWaits();
  expect(rig.advance(64_999).calls("mail")).toHaveLength(reads);
  expect(beat(rig, naming("m1")).calls("mail")).toHaveLength(reads + 1);
  const other = twoWaits();
  expect(other.rig.advance(64_999).calls("mail")).toHaveLength(other.reads);
  expect(other.rig.advance(65_000).calls("mail")).toHaveLength(other.reads + 1);
});

test("rule 6: a copy that cannot be read and comes from a connection that was given up counts for nothing", () => {
  const rig = idle();
  saveAll(rig);
  const { connection } = heartbeatFence(rig.state, rig.now);
  reconnect(rig).answer("mail", page());
  const before = rig.state;
  const unreadable = {
    kind: "live-unreadable",
    own: true,
    mailbox: { id: "m2", seq: 1n },
  } as const;
  rig.event({ ...unreadable, connection }).run();
  expect(rig.state).toEqual(before);
  const reads = rig.calls("mail").length;
  rig.event({ ...unreadable, connection: heartbeatFence(rig.state, rig.now).connection }).run();
  expect(rig.calls("mail")).toHaveLength(reads + 1);
});

test("rule 2: a live copy behind one that was put off is dropped, and a read brings both after the five seconds", () => {
  const rig = idle();
  saveAll(rig);
  comes(rig, copy(1)).word("m1", "not-now");
  const reads = rig.calls("mail").length;
  comes(rig, copy(2));
  expect(rig.state.row.entries.map(({ key }) => key)).toEqual(["m1"]);
  expect(rig.state.counters.dropped).toBe(1);
  expect(rig.advance(4_999).calls("mail")).toHaveLength(reads);
  expect(
    rig
      .advance(5_000)
      .given()
      .map(({ call }) => call)
  ).toEqual([1, 2]);
});

test("rule 11: a late bad_request to a list whose sign-in still waits its turn ends no wait", () => {
  const rig = idle();
  saveAll(rig);
  const old = changes(rig, "c1").last("list");
  const newer = rig.advance(10_000).last("list");
  expect(newer.call).toBeGreaterThan(old.call);
  answerTo(rig, newer, refusal("unavailable", { retry_after_ms: 60_000 }));
  beat(rig, { ...known(), replaces_wanted: true });
  answerTo(rig, old, refusal("bad_request"));
  const lists = rig.calls("list").length;
  expect(rig.advance(69_999).calls("list")).toHaveLength(lists);
  expect(rig.advance(70_000).calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request.request).toMatchObject({ start: true });
});

function twoTries(verb: "list" | "mail" | "receipt" | "refuse") {
  const rig = idle();
  saveAll(rig);
  if (verb === "list") changes(rig, "c1");
  else if (verb === "mail") beat(rig, known(2n));
  else comes(rig, copy(1)).word("m1", verb === "refuse" ? "never" : "handled");
  const old = rig.last(verb);
  const pause = verb === "list" ? 10_000 : 5_000;
  const newer = rig.advance(pause).last(verb);
  expect(newer.call).toBeGreaterThan(old.call);
  return { rig, old, newer, pause };
}

const PLACES = {
  mailbox_id: "m1",
  log_id: "l1",
  places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
};

test("rule 11: a useful answer to an older receipt leaves the pause that a newer one's useless answer began", () => {
  const { rig, old, newer } = twoTries("receipt");
  rig.event({ kind: "malformed", call: newer.call }).run();
  answerTo(rig, old, { result: PLACES });
  comes(rig, copy(2)).word("m2", "handled");
  expect(rig.advance(14_999).last("receipt").call).toBe(newer.call);
  expect(rig.advance(15_000).last("receipt").call).toBeGreaterThan(newer.call);
});

test("rule 11: a wait that the service names for an older receipt holds the next one after a newer one's answer", () => {
  const { rig, old, newer } = twoTries("receipt");
  answerTo(rig, newer, { result: PLACES });
  comes(rig, copy(2));
  answerTo(rig, old, refusal("unavailable", { retry_after_ms: 20_000 }));
  rig.word("m2", "handled");
  expect(rig.advance(24_999).last("receipt").call).toBe(newer.call);
  expect(rig.advance(25_000).last("receipt").call).toBeGreaterThan(newer.call);
});

test.each(["list", "mail", "receipt", "refuse"] as const)(
  "rule 11: a bad_request to an older try counts for nothing while a newer one is out: %s",
  (verb) => {
    const { rig, old, newer, pause } = twoTries(verb);
    answerTo(rig, old, refusal("bad_request"));
    expect(rig.acts.filter(({ kind }) => kind === "tell")).toEqual([]);
    expect(rig.advance(3 * pause - 1).last(verb).call).toBe(newer.call);
    expect(rig.advance(3 * pause).last(verb).call).toBeGreaterThan(newer.call);
  }
);

test.each(["list", "mail", "receipt", "refuse"] as const)(
  "rule 11: a bad_request to an older try counts for nothing after the newer one was told to wait: %s",
  (verb) => {
    const { rig, old, newer, pause } = twoTries(verb);
    answerTo(rig, newer, refusal("unavailable", { retry_after_ms: 60_000 }));
    answerTo(rig, old, refusal("bad_request"));
    expect(rig.acts.filter(({ kind }) => kind === "tell")).toEqual([]);
    expect(rig.advance(pause + 59_999).last(verb).call).toBe(newer.call);
    expect(rig.advance(pause + 60_000).last(verb).call).toBeGreaterThan(newer.call);
  }
);

test("rule 11: a bad_request to an older try of a refusal counts for nothing after the newer one heard of another mailbox", () => {
  const rig = beat(idle(), { ...known(), mailbox_id: "m2" });
  rig.answer("mail", page([], 0n, { mailbox_id: "m2" }));
  beat(rig, known(1n))
    .answer("mail", page([copy(1)]))
    .word("m1", "never");
  const old = rig.last("refuse");
  const newer = rig.advance(5_000).last("refuse");
  expect(newer.call).toBeGreaterThan(old.call);
  answerTo(rig, newer, refusal("other_mailbox", { mailbox_id: "m2" }));
  answerTo(rig, old, refusal("bad_request"));
  expect(rig.acts.filter(({ kind }) => kind === "tell")).toEqual([]);
});

test("rule 11: another mailbox named to an older try of a refusal leaves the pause of the newer one as it is", () => {
  const rig = beat(idle(), { ...known(), mailbox_id: "m2" });
  rig.answer("mail", page([], 0n, { mailbox_id: "m2" }));
  beat(rig, known(1n))
    .answer("mail", page([copy(1)]))
    .word("m1", "never");
  const old = rig.last("refuse");
  const newer = rig.advance(5_000).last("refuse");
  answerTo(rig, old, refusal("other_mailbox", { mailbox_id: "m2" }));
  expect(rig.advance(14_999).last("refuse").call).toBe(newer.call);
  expect(rig.advance(15_000).last("refuse").call).toBeGreaterThan(newer.call);
});

test("rule 11: the refusal of a later message makes no older try of an earlier one", () => {
  const rig = idle();
  saveAll(rig);
  comes(rig, copy(1)).word("m1", "never");
  const first = rig.last("refuse");
  comes(rig, copy(2)).word("m2", "never");
  expect(rig.last("refuse").call).toBeGreaterThan(first.call);
  answerTo(rig, first, refusal("bad_request"));
  expect(rig.acts).toContainEqual({
    kind: "tell",
    notice: { kind: "call-unfit", call: "refuse" },
  });
});

test.each(["bad_request", "code_of_a_later_release"])(
  "rule 10: a list that was refused with %s has brought no topic, so one that another program followed since is told",
  (code) => {
    const rig = idle();
    saveAll(rig);
    changes(rig, "c1");
    answerTo(rig, rig.last("list"), refusal(code));
    changes(rig, "c2", "unfollow").advance(90_000).event({ kind: "beat" }).run();
    expect(rig.last("list").request.request).toMatchObject({ add: [], remove: [T] });
    const result = {
      status: "changed",
      context_id: "c",
      list: { ...list, list_seq: 2n, topics: [T] },
    };
    answerTo(rig, rig.last("list"), { result });
    expect(rig.state.follows.news.flatMap(({ news }) => news.takenOn)).toEqual([
      { topic: T, reason: "changed_elsewhere" },
    ]);
  }
);

test("rule 11: a bad_request to a list for new rights lets the sign-in go that has become due since", () => {
  const rig = idle().event({ kind: "rights" }).event({ kind: "up" }).run();
  const old = rig.last("list");
  expect(old.request.request).toMatchObject({ start: false, add: [] });
  beat(rig, { ...known(), replaces_wanted: true });
  answerTo(rig, old, refusal("bad_request"));
  expect(rig.acts.filter(({ kind }) => kind === "tell")).toEqual([UNFIT]);
  expect(rig.advance(10_000).last("list").call).toBeGreaterThan(old.call);
  expect(rig.last("list").request.request).toMatchObject({ start: true });
});

test("rule 13: a late answer that names the mailbox which its own call has named says nothing of the present one", () => {
  const rig = idle();
  saveAll(rig);
  comes(rig, copy(1)).word("m1", "never");
  const old = rig.last("refuse");
  beat(rig, { ...known(), mailbox_id: "m2" });
  answerTo(rig, old, refusal("other_mailbox", { mailbox_id: "m1" }));
  rig.answer("mail", page([], 0n, { mailbox_id: "m2" }));
  const reads = rig.calls("mail").length;
  expect(rig.advance(60_000).calls("mail")).toHaveLength(reads);
  expect(rig.state.mailbox).toMatchObject({ store: "m2", reading: "stands" });
});

test("rule 13: a late success of a receipt says nothing of the present mailbox but where its call named another one", () => {
  for (const [name, more] of [
    ["m1", 0],
    ["m3", 1],
  ] as const) {
    const rig = idle();
    saveAll(rig);
    comes(rig, copy(1)).word("m1", "handled");
    const old = rig.last("receipt");
    rig.advance(6_250);
    beat(rig, { ...known(), mailbox_id: "m2" });
    answerTo(rig, rig.last("receipt"), refusal("other_mailbox", { mailbox_id: "m2" }));
    rig.answer("mail", page([], 0n, { mailbox_id: "m2" }));
    const reads = rig.calls("mail").length;
    answerTo(rig, old, { result: { mailbox_id: name, log_id: "l1", places: new Map() } });
    expect(rig.advance(rig.now + 1_000).calls("mail")).toHaveLength(reads + more);
  }
});

test("rule 7: the pause of a change that was overtaken goes on where the service has called a newer try wrong", () => {
  const { rig } = new Overtaken().changed().changed();
  const older = rig.advance(5_000).last("list");
  const newer = rig.advance(15_000).last("list");
  expect(newer.call).toBeGreaterThan(older.call);
  answerTo(rig, newer, refusal("bad_request"));
  const result = { status: "changed", context_id: "c", list: { ...list, list_seq: 9n } };
  answerTo(rig, older, { result });
  saveAll(rig);
  const { length } = rig.calls("list");
  const fence = heartbeatFence(rig.state, rig.now);
  rig.event({ kind: "beat" }).run();
  rig.event({ kind: "heartbeat", fence, mail: { ...known(), list_seq: 9n } }).run();
  expect(rig.advance(24_999).calls("list")).toHaveLength(length);
  expect(rig.advance(25_000).calls("list")).toHaveLength(length + 1);
});

for (const kind of ["receipt", "refuse"] as const) {
  test(`rule 11: the pause after another mailbox was named goes on over a new connection, but for one ${kind}`, () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, copy(1)).word("m1", kind === "receipt" ? "handled" : "never");
    const calls = () => rig.calls(kind).length;
    const isElsewhere = () => {
      answerTo(rig, rig.last(kind), refusal("other_mailbox", { mailbox_id: "m2" }));
      rig.answer("mail", page([copy(1)]));
    };
    isElsewhere();
    rig.advance(6_250);
    isElsewhere();
    const before = calls();
    reconnect(rig).answer("mail", page([copy(1)]));
    expect(calls()).toBe(before + 1);
    rig.advance(rig.now + 9_999);
    expect(calls()).toBe(before + 1);
    rig.advance(rig.now + 2_501);
    expect(calls()).toBe(before + 2);
  });
}
