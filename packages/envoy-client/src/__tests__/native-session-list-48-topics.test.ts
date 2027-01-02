import { expect, test } from "bun:test";
import type {
  SessionCallRefusal,
  SessionList,
  SessionListChange,
} from "@legion/contracts/envoy-native";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import {
  answerTo,
  beat,
  copy,
  gap,
  idle,
  known,
  list,
  messages,
  page,
  type Rig,
  STORED,
  saveAll,
  serve,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import {
  changed as changedTo,
  contended,
  other,
  own,
  signedIn,
  third,
} from "../../test/native/session-rights-bench";

const MINUTE = 60_000;
const TEN_MINUTES = 10 * MINUTE;
const follow = (topic: string, id = `on-${topic}`) => ({ id, topic, kind: "follow" }) as const;
const unfollow = (topic: string) => ({ id: `off-${topic}`, topic, kind: "unfollow" }) as const;
const off = (reason: string, ...topics: readonly string[]) => ({
  taken_off: new Map([[reason, topics]]),
});
const listOf = (seq: number, change: Partial<SessionList> = {}): SessionList => ({
  ...list,
  list_seq: BigInt(seq),
  list_id: `list-${seq}`,
  ...change,
});
const stored = (seq: number, change: Partial<SessionList> = {}, rest: object = {}) => ({
  ...STORED,
  list: listOf(seq, change),
  ...rest,
});
const changed = (seq: number, change: Partial<SessionList> = {}) => ({
  status: "changed",
  context_id: "c",
  list: listOf(seq, change),
});
const noList = { status: "no_list", last_write: null };
const isOut = (rig: Rig, kind: "list" | "mail"): boolean =>
  rig.state.attempts.some((attempt) => attempt.kind === kind);
const asks = (rig: Rig): Omit<SessionListChange, "presence" | "request_id"> => {
  const { request } = rig.last("list").request;
  if (!("base" in request)) throw new Error("no list that asks");
  return request;
};
const told = (rig: Rig, kind: string): number =>
  rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === kind).length;

class Followed {
  now = listOf(10, { topics: ["C"] });
  readonly host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["C"] },
  });
  readonly rig = this.host.start();

  constructor(readonly isSlow: boolean) {
    this.settle();
    this.rig.answer("mail", page());
  }

  lists(...topics: readonly string[]): void {
    this.now = { ...this.now, list_seq: this.now.list_seq + 1n, topics };
  }

  answers(): void {
    this.now = serve(this.rig, this.now);
    if (!this.isSlow) this.host.saveAll(this.rig);
  }

  settle(): void {
    while (isOut(this.rig, "list") || this.rig.state.saving !== undefined) {
      if (isOut(this.rig, "list")) this.now = serve(this.rig, this.now);
      this.host.saveAll(this.rig);
    }
  }
}

for (const isSlow of [true, false])
  for (const isSent of [true, false])
    test(`FO32: a topic that another program ends twice around the agent's end and follow is told off once for each time and then followed, the save slow: ${isSlow}, the end sent: ${isSent}`, () => {
      const run = new Followed(isSlow);
      const { host, rig } = run;
      host.change(rig, [follow("V")]);
      run.answers();
      if (isSent) host.change(rig, [unfollow("C")]);
      run.lists("V");
      host.change(rig, isSent ? [follow("C")] : [unfollow("C"), follow("C")]);
      run.answers();
      run.lists("V", "C");
      for (const topics of [["V"], undefined] as const) {
        rig.advance(rig.now + 30_000);
        if (isOut(rig, "list")) run.answers();
        if (topics !== undefined) run.lists(...topics);
      }
      for (let n = 0; n < 4; n += 1) {
        run.settle();
        rig.advance(rig.now + 30_000);
      }
      const words = host.saved.flatMap(({ answered, takenOff, takenOn }) => [
        ...takenOff.map(({ topic }) => `${topic} off`),
        ...takenOn.map(({ topic }) => `${topic} on`),
        ...answered.filter((id) => id === "on-C").map(() => "C followed"),
      ]);
      expect(words.at(-1)).toBe("C followed");
      const ends = words.slice(0, -1);
      expect(new Set(ends)).toEqual(new Set(["C off"]));
      expect(ends.length).toBeLessThanOrEqual(2);
      expect(run.now.topics).toContain("C");
      expect(host.options).toMatchObject({ changes: [], savedList: { topics: run.now.topics } });
    });

test.each([true, false])(
  "FO32: no word comes where only the agent's own end has taken the topic off, the save slow: %p",
  (isSlow) => {
    const run = new Followed(isSlow);
    const { host, rig } = run;
    host.change(rig, [follow("V")]);
    run.answers();
    host.change(rig, [unfollow("C")]);
    expect(asks(rig).remove).toEqual(["C"]);
    run.lists("V");
    host.change(rig, [follow("C")]);
    rig.advance(rig.now + 10_000);
    for (let n = 0; n < 4; n += 1) {
      run.settle();
      rig.advance(rig.now + 30_000);
    }
    expect(host.told()).toEqual({ on: [], off: [] });
    expect(run.now.topics).toContain("C");
    expect(host.options.changes).toEqual([]);
  }
);

const LATER = { later: { topics: ["T"], retry_after_ms: MINUTE } };

for (const wasFollowed of [true, false]) {
  const words = [{ ...follow("T"), ...(wasFollowed ? { wasFollowed } : {}) }];

  const lost = (): { readonly host: SessionRecord; readonly rig: Rig } => {
    const host = new SessionRecord({ changes: [], isNew: false });
    const rig = host.start().answer("list", stored(1)).answer("mail", page());
    host.saveAll(rig);
    host.change(rig, words);
    rig.answer("list", stored(2, {}, LATER));
    host.saveAll(rig);
    beat(rig, { ...known(), log_id: "l2", list_seq: null });
    expect(asks(rig)).toMatchObject({ start: true, whole: false, base: null, add: [] });
    rig.answer("list", noList);
    host.whole(rig, words);
    host.saveAll(rig);
    expect(asks(rig)).toMatchObject({ whole: true, add: ["T"] });
    return { host, rig };
  };
  const isTaken = (host: SessionRecord, rig: Rig, seq: number): void => {
    rig.answer("list", stored(seq, { log_id: "l2", topics: ["T"] }));
    host.saveAll(rig);
    rig.answer("mail", page([], 0n, { log_id: "l2", gaps: [gap()] }));
    expect(rig.given().at(-1)?.item).toMatchObject({ kind: "gap", followsSlept: true });
    const lists = rig.calls("list").length;
    rig.advance(rig.now + 2 * MINUTE);
    host.saveAll(rig);
    expect(rig.calls("list")).toHaveLength(lists);
    expect(host.options.changes).toEqual([]);
  };
  const isLostAgain = (host: SessionRecord, rig: Rig): void => {
    if (!isOut(rig, "list"))
      beat(rig, { ...known(), log_id: "l2", list_seq: null, list_write: null });
    for (let n = 0; !asks(rig).whole; n += 1) {
      if (n > 2) throw new Error("no whole list");
      rig.answer("list", noList);
      if (rig.state.whole !== undefined) host.whole(rig, words);
      host.saveAll(rig);
    }
    expect(asks(rig).add).toContain("T");
  };

  test(`FO34: the host's whole list names a topic that waits in later, marked: ${wasFollowed}`, () => {
    const { host, rig } = lost();
    isTaken(host, rig, 1);
  });
  if (!wasFollowed) continue;

  test("FO34: so does the next one where the list is lost again before the wait is over", () => {
    const { host, rig } = lost();
    rig.answer("list", stored(1, { log_id: "l2" }, LATER));
    host.saveAll(rig);
    rig.answer("mail", page([], 0n, { log_id: "l2" })).advance(rig.now + 10_000);
    isLostAgain(host, rig);
    isTaken(host, rig, 2);
  });

  test.each([
    ["a start", ["start", "loss"]],
    ["two starts", ["start", "start", "loss"]],
    ["a start, a further loss and another start", ["start", "loss", "start", "loss"]],
  ])("FO34: so it does after %s in between", (_, steps) => {
    const { host, rig: first } = lost();
    first.answer("list", stored(1, { log_id: "l2" }, LATER));
    host.saveAll(first);
    let rig = first;
    for (const step of steps) {
      if (step === "start") rig = host.start();
      else isLostAgain(host, rig);
    }
    isTaken(host, rig, 2);
  });
}

test("FO34: the stored of the remembered whole list settles the new follow of its topic, and the end of the other goes by itself", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", stored(1, { topics: ["T1", "T2"] }));
  rig.answer("mail", page());
  host.saveAll(rig);
  host.change(rig, [unfollow("T1"), follow("T2")]);
  expect(asks(rig)).toMatchObject({ whole: false, remove: ["T1"] });
  rig.answer("list", noList);
  host.saveAll(rig);
  expect(asks(rig)).toMatchObject({ whole: true, add: ["T1", "T2"] });
  rig.answer("list", stored(2, { topics: ["T1", "T2"] }));
  host.saveAll(rig);
  expect(host.options.changes).toEqual([unfollow("T1")]);
  expect(asks(rig)).toMatchObject({ whole: false, add: [], remove: ["T1"] });
  rig.answer("list", stored(3, { topics: ["T2"] }));
  host.saveAll(rig);
  expect([host.options.changes, host.told()]).toEqual([[], { on: [], off: [] }]);
});

type Answer = (asked: SessionListChange, nth: number) => object | SessionCallRefusal;

function rounds(rig: Rig, answer: Answer, ms = TEN_MINUTES): readonly number[] {
  const times: number[] = [];
  for (const until = rig.now + ms; ; rig.advance(Math.min(until, rig.at ?? until))) {
    saveAll(rig);
    while (isOut(rig, "list") && times.length < 100) {
      const act = rig
        .calls("list")
        .find(({ call }) => rig.state.attempts.some((open) => open.call === call));
      if (act === undefined || "end" in act.request.request) throw new Error("no list is out");
      times.push(rig.now / 1_000);
      const word = answer(act.request.request as SessionListChange, times.length);
      answerTo(
        rig,
        act,
        "code" in word ? { refusal: word as SessionCallRefusal } : { result: word }
      );
      if (rig.state.whole !== undefined)
        rig.event({ kind: "whole", words: [{ ...follow("A"), wasFollowed: true }] }).run();
      saveAll(rig);
    }
    if (rig.now >= until || times.length === 100) return times;
  }
}

const grow = (times: readonly number[]): void => {
  const later = times.filter((time) => time >= 95);
  expect(times.filter((time) => time === 0).length).toBeLessThanOrEqual(6);
  expect(later.length).toBeLessThanOrEqual(2 * 18);
  expect(times.length).toBeLessThanOrEqual(60);
  expect(times.at(-1)).toBeGreaterThan(540);
};

test("FO35: a lower changed and stored in turn let the parts of a list that was too long go with growing pauses", () => {
  const rig = idle();
  saveAll(rig);
  const changes = ["A", "B", "C"].map((topic) => follow(topic));
  rig.event({ kind: "changes", changes }).run();
  grow(
    rounds(rig, ({ add, saved }, nth) => {
      if (add.length + saved.length > 1) return { code: "list_too_large" };
      return nth % 2 === 0
        ? stored(5_000 - 2 * nth, off("no_right", `X${nth}`))
        : changed(5_000 - 2 * nth - 1);
    })
  );
});

test.each(["changed", "no_list"])(
  "FO35: saved hears %s each time, and a list between names a removal anew: the lists go with growing pauses",
  (status) => {
    const rig = idle();
    saveAll(rig);
    beat(rig, { ...known(), ...off("no_right", "T") });
    const said: (readonly string[])[] = [];
    const times = rounds(rig, ({ saved, whole }, nth) => {
      const removal = off("no_right", Math.floor(nth / 2) % 2 === 0 ? "T" : "U");
      if (status === "changed") return changed(nth + 1, removal);
      said.push(saved);
      return whole ? stored(nth + 1, removal) : noList;
    });
    expect(said.length === 0 || said.filter((topics) => topics.length > 0).length > 5).toBe(true);
    grow(times);
  }
);

test("FO37: after other rights the first list goes at once, and the pauses after changed begin at 5 seconds", () => {
  const rig = signedIn(contended().advance(TEN_MINUTES));
  saveAll(rig.answer("list", changedTo(5n)));
  saveAll(rig.advance(rig.now + 5_000).answer("list", changedTo(6n)));
  saveAll(rig.advance(rig.now + 10_000).answer("list", changedTo(7n, own.context_id)));
  rig.advance(rig.now + 1_000);
  const from = rig.now;
  const tokens = () => rig.acts.filter(({ kind }) => kind === "sign-in-again").length;
  const before = tokens();
  const next = { ...own, context_id: third };
  rig.event({ kind: "rights", under: next }).event({ kind: "up", under: next }).run();
  const times: number[] = [];
  for (let seq = 8n; rig.now < from + TEN_MINUTES; rig.advance(rig.at ?? Infinity)) {
    if (!isOut(rig, "list")) continue;
    times.push((rig.now - from) / 1_000);
    if (times.length > 100) throw new Error("a list goes in every instant");
    signedIn(rig.answer("list", changedTo(seq++, other)));
    saveAll(rig);
  }
  expect(times.slice(0, 7)).toEqual([0, 10, 15, 25, 45, 75, 105]);
  const pauses = times.slice(5).map((time, n) => time - (times[n + 4] ?? 0));
  expect(new Set(pauses)).toEqual(new Set([30]));
  expect(tokens() - before).toBeLessThanOrEqual(times.length);
});

test("FO38: the host is asked only once the failing save of a removal is through, hears of the standstill after two minutes, and the list goes without the topic", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [follow("T"), follow("U")] }).run();
  saveAll(rig.answer("list", stored(2, { topics: ["T", "U"], came_by: 5n })));
  const since = rig.now;
  beat(rig, { ...known(1n), list_seq: 2n, ...off("private_project", "T") });
  if (isOut(rig, "mail")) rig.answer("mail", page());
  beat(rig, { ...known(1n), list_seq: null, list_write: null, ...off("private_project", "T") });
  rig.answer("list", { ...noList, came_by: 7n });
  const lists = rig.calls("list").length;
  for (let ms = 5_000; ms < 3 * MINUTE; ms += 5_000) {
    const { saving } = rig.state;
    if (saving !== undefined) rig.event({ kind: "save-failed", id: saving.id }).run();
    expect(rig.state.whole).toBeUndefined();
    expect(told(rig, "mail-silent")).toBe(rig.now - since < 2 * MINUTE ? 0 : 1);
    rig.advance(since + ms);
  }
  expect(rig.calls("list")).toHaveLength(lists);
  saveAll(rig.advance(since + 3 * MINUTE));
  expect(rig.state.whole).toBeDefined();
  rig.event({ kind: "whole", words: [{ ...follow("U"), wasFollowed: true }] }).run();
  saveAll(rig);
  expect(asks(rig)).toMatchObject({ whole: true, add: ["U"], came_by: 7n });
  saveAll(rig.answer("list", stored(3, { topics: ["U"], came_by: 7n })));
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
  expect(told(rig, "mail-silent")).toBe(1);
});

test("FO39: a removal that one heartbeat names with another log is told with its reason, though another program confirms it first", () => {
  const run = new Followed(false);
  const { host, rig } = run;
  beat(rig, { ...known(), log_id: "l2", list_seq: 3n, ...off("private_project", "C") });
  expect(asks(rig)).toMatchObject({ start: true, base: null });
  rig.answer("list", stored(4, { log_id: "l2" }));
  host.saveAll(rig);
  expect(host.saved.flatMap(({ takenOff }) => takenOff)).toEqual([
    { topic: "C", reason: "private_project" },
  ]);
});

test("FO39: a follow that is made again and refused for another reason while a save is slow is told with the newer reason", () => {
  const run = new Followed(true);
  const { host, rig } = run;
  host.change(rig, [follow("V")]);
  rig.answer("list", stored(11, { topics: ["C", "V"] }));
  host.change(rig, [follow("T", "first")]);
  rig.answer(
    "list",
    stored(12, { topics: ["C", "V"] }, { refused: [{ topic: "T", reason: "no_right" }] })
  );
  host.change(rig, [follow("T", "second")]);
  rig.answer(
    "list",
    stored(13, { topics: ["C", "V"] }, { refused: [{ topic: "T", reason: "private_project" }] })
  );
  host.saveAll(rig);
  const words = host.saved.filter(({ refused }) => refused.length > 0);
  expect(words.at(-1)).toMatchObject({ refused: [{ topic: "T", reason: "private_project" }] });
  expect(words.at(-1)?.answered).toContain("second");
  expect(host.saved.flatMap(({ answered }) => answered)).toContain("first");
  expect(host.options.changes).toEqual([]);
});

test("HB18: a mail part that names a wait of more than five minutes leaves the session live and its role held", async () => {
  const bench = new Bench();
  bench.start(true);
  await bench.run(1_000);
  const beats = () => bench.calls("heartbeat").length;
  const before = beats();
  const unknown = { answer: { mailUnknown: 6 * MINUTE } } as const;
  bench.service.plan("heartbeat", ...Array.from({ length: 20 }, () => unknown));
  await bench.run(TEN_MINUTES);
  expect(beats() - before).toBeGreaterThanOrEqual(6);
  expect(Object.keys(bench.service.presences(SESSION))).toEqual(["p1"]);
  expect(bench.notices.filter(({ kind }) => kind.startsWith("presence"))).toEqual([]);
  expect(bench.roles.asked.filter(({ verb }) => verb === "claim")).toHaveLength(1);
  expect(bench.broken()).toEqual([]);
  bench.mail.crash();
});

test("EN9: the end of a presence that is answered bad_request goes once, and the host is told once", async () => {
  const bench = new Bench();
  const mail = bench.session();
  await bench.run(1_000);
  const before = bench.calls("heartbeat").length;
  bench.service.plan(
    "heartbeat",
    ...Array.from({ length: 20 }, () => ({ answer: "bad_request" }) as const)
  );
  void mail.end(10_000);
  await bench.run(10_000);
  expect(bench.calls("heartbeat")).toHaveLength(before + 1);
  const refusals = bench.notices.filter(({ kind }) => kind === "presence-refused").length;
  expect(refusals + bench.logs.filter((line) => line.includes("bad_request")).length).toBe(1);
});
