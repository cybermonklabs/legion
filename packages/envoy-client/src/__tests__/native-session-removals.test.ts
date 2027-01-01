import { expect, test } from "bun:test";
import type { SessionList } from "@legion/contracts/envoy-native";
import {
  known,
  list,
  page,
  type Rig,
  reconnect,
  STORED,
  serve,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";

const MINUTE = 60_000;
const reason = "private_project";
const follow = (id: string, topic: string) => ({ id, topic, kind: "follow" }) as const;

class Followed {
  now: SessionList = { ...list, list_seq: 10n, topics: ["T", "U"] };
  readonly host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T", "U"] },
  });
  rig: Rig;

  constructor() {
    this.rig = this.start();
  }

  start(): Rig {
    this.rig = this.host.start();
    this.settle();
    this.rig.answer("mail", page());
    return this.rig;
  }

  isAsked(kind: "list" | "mail"): boolean {
    return this.rig.state.attempts.some((attempt) => attempt.kind === kind);
  }

  serve(): void {
    while (this.isAsked("list")) this.now = serve(this.rig, this.now);
  }

  settle(): void {
    while (this.isAsked("list") || this.rig.state.saving !== undefined) {
      this.serve();
      this.host.saveAll(this.rig);
    }
  }

  takeOff(topic = "T"): void {
    this.now = {
      ...this.now,
      list_seq: this.now.list_seq + 1n,
      topics: this.now.topics.filter((name) => name !== topic),
      taken_off: new Map([[reason, [topic]]]),
    };
  }

  beat(change: Partial<ReturnType<typeof known>> = {}): void {
    const { list_seq, taken_off } = this.now;
    const mail = { ...known(), list_seq, taken_off, ...change };
    this.rig
      .event({ kind: "heartbeat", fence: heartbeatFence(this.rig.state, this.rig.now), mail })
      .run();
  }

  added(): readonly string[] {
    return this.rig
      .calls("list")
      .flatMap(({ request }) =>
        request.verb === "list" && "add" in request.request ? request.request.add : []
      );
  }
}

for (const how of ["heard", "lost", "slow"] as const)
  test(`FO12: a topic that the service took off is told once and not added again, and new follows stand: ${how}`, () => {
    const run = new Followed();
    run.takeOff();
    if (how !== "lost") run.beat();
    run.host.change(run.rig, [follow("v", "V")]);
    if (how === "slow")
      for (let n = 0; n < 10; n++) {
        run.serve();
        run.rig.advance(run.rig.now + MINUTE);
        run.beat();
      }
    expect(run.host.told()).toEqual({ on: [], off: [] });
    run.settle();
    expect(run.now.topics).toEqual(["U", "V"]);
    run.host.change(run.rig, [follow("w", "W")]);
    run.settle();
    run.beat();
    run.settle();
    expect(run.host.told()).toEqual({ on: [], off: ["T"] });
    expect(run.host.saved.flatMap(({ takenOff }) => takenOff)).toEqual([{ topic: "T", reason }]);
    expect(run.added()).not.toContain("T");
    expect([run.now.topics, run.now.taken_off]).toEqual([["U", "V", "W"], new Map()]);
    expect(run.host.options).toMatchObject({ changes: [], savedList: { topics: ["U", "V", "W"] } });
  });

test("FO12: while the notice waits ten minutes for its save no list adds the topic, also over a broken connection", () => {
  const run = new Followed();
  run.now = { ...run.now, list_seq: 9n, topics: ["U"] };
  run.beat();
  run.serve();
  run.takeOff();
  run.beat();
  run.host.whole(run.rig, [{ ...follow("t", "T"), wasFollowed: true }]);
  run.host.change(run.rig, [follow("new", "T"), follow("v", "V")]);
  for (let n = 0; n < 10; n++) {
    run.serve();
    run.rig.advance(run.rig.now + MINUTE);
    if (n === 4) reconnect(run.rig);
  }
  expect(run.added()).not.toContain("T");
  expect(run.now.topics).toContain("V");
  run.settle();
  expect(run.now.topics).toEqual(["U", "V", "T"]);
  expect(run.host.told()).toEqual({ on: [], off: ["T"] });
  expect(run.host.options.changes).toEqual([]);
  expect(new Set(run.host.saved.flatMap(({ answered }) => answered))).toEqual(
    new Set(["new", "v"])
  );
});

test("FO12: a follow made after the notice goes out after a restart, though the notice can come once more", () => {
  const run = new Followed();
  run.takeOff();
  run.beat();
  run.host.saveAll(run.rig);
  run.host.change(run.rig, [follow("new", "T")]);
  if (!run.added().includes("T")) {
    run.now = serve(run.rig, run.now);
    run.host.saveAll(run.rig);
  }
  expect(run.rig.last("list").request).toMatchObject({ request: { add: ["T"], saved: ["T"] } });
  run.start();
  expect(run.now.topics).toEqual(["U", "T"]);
  expect(new Set(run.host.told().off)).toEqual(new Set(["T"]));
  expect(run.host.options.changes).toEqual([]);
  const told = run.host.told().off.length;
  run.takeOff();
  run.beat();
  run.settle();
  expect(run.host.told().off).toHaveLength(told + 1);
});

test("FO12: an unknown answer to a heartbeat brings no second notice of the same removal", () => {
  const run = new Followed();
  run.takeOff();
  run.beat();
  run.settle();
  const mail = { state: "unknown", retry_after_ms: 1_000 } as const;
  run.rig
    .event({ kind: "heartbeat", fence: heartbeatFence(run.rig.state, run.rig.now), mail })
    .run();
  run.beat();
  run.settle();
  expect(run.host.told()).toEqual({ on: [], off: ["T"] });
});

test("FO12: an unknown answer to a heartbeat before the word saved is stored brings no second notice", () => {
  const run = new Followed();
  run.takeOff();
  run.beat();
  run.host.saveAll(run.rig);
  const mail = { state: "unknown", retry_after_ms: 1_000 } as const;
  run.rig
    .event({ kind: "heartbeat", fence: heartbeatFence(run.rig.state, run.rig.now), mail })
    .run();
  run.beat();
  run.settle();
  expect(run.host.told()).toEqual({ on: [], off: ["T"] });
});

for (const isSaved of [false, true])
  test(`FO12: another program follows the topic again and the host hears it once, after a stop ${isSaved ? "behind" : "before"} the save of that list`, () => {
    const run = new Followed();
    run.takeOff();
    run.beat();
    run.settle();
    expect(run.host.options.savedList?.topics).toEqual(["U"]);
    run.now = {
      ...run.now,
      list_seq: run.now.list_seq + 1n,
      topics: ["U", "T"],
      taken_off: new Map(),
    };
    run.host.change(run.rig, [follow("v", "V")]);
    run.serve();
    if (isSaved) run.host.saveAll(run.rig);
    run.start();
    expect(run.host.told()).toEqual({ on: ["T"], off: ["T"] });
    expect(new Set(run.host.options.savedList?.topics)).toEqual(new Set(["T", "U", "V"]));
  });

for (const kinds of [
  ["follow", "unfollow"],
  ["unfollow", "follow"],
] as const)
  test(`FO12: the ${kinds.join(" and the ")} of the agent, stored while a save is slow, explain nothing that another program does after them`, () => {
    const run = new Followed();
    const topic = kinds[0] === "follow" ? "C" : "T";
    const words = kinds.map((kind) => ({ id: `${kind}-${topic}`, topic, kind }));
    const saves = run.host.saved.length;
    run.host.change(run.rig, [follow("v", "V")]);
    run.serve();
    for (const word of words) {
      run.host.change(run.rig, [word]);
      run.serve();
      expect(run.now.topics.includes(topic)).toBe(word.kind === "follow");
    }
    const others = run.now.topics.filter((name) => name !== topic);
    const isBack = !run.now.topics.includes(topic);
    run.now = {
      ...run.now,
      list_seq: run.now.list_seq + 1n,
      topics: isBack ? [...others, topic] : others,
    };
    run.beat();
    run.serve();
    expect(run.host.saved).toHaveLength(saves);
    run.settle();
    const told = [{ topic, reason: "changed_elsewhere" as const }];
    expect(run.host.saved.flatMap(({ takenOn }) => takenOn)).toEqual(isBack ? told : []);
    expect(run.host.saved.flatMap(({ takenOff }) => takenOff)).toEqual(isBack ? [] : told);
    expect(run.host.saved.flatMap(({ answered }) => answered)).toEqual([
      "v",
      ...words.map(({ id }) => id),
    ]);
    expect(run.host.options).toMatchObject({
      changes: [],
      savedList: { topics: run.now.topics },
    });
  });

function takenOffWhileAsked(): Followed {
  const run = new Followed();
  run.beat({ log_id: "l2", list_seq: null });
  expect(run.rig.last("list").request).toMatchObject({
    request: { start: true, whole: false, base: null },
  });
  run.rig.answer("list", { status: "no_list", last_write: null });
  run.host.untilAsked(run.rig);
  expect(run.host.options.listWasAsked).toBe(true);
  run.beat({ log_id: "l2", list_seq: null, taken_off: new Map([[reason, ["T"]]]) });
  return run;
}

const marked = (topic: string) => ({ ...follow(topic, topic), wasFollowed: true }) as const;

test("FO12: a removal is told once with its reason where no list stands in a new log and the host is asked for its topics", () => {
  const run = takenOffWhileAsked();
  run.host.saveAll(run.rig);
  run.beat({ log_id: "l2", list_seq: null, taken_off: new Map([[reason, ["T"]]]) });
  run.host.whole(run.rig, [marked("U")]);
  run.host.saveAll(run.rig);
  expect(run.host.saved.flatMap(({ takenOff }) => takenOff)).toEqual([{ topic: "T", reason }]);
  expect(run.host.told().on).toEqual([]);
  expect(run.rig.last("list").request).toMatchObject({
    request: { start: true, whole: true, base: null, add: ["U"] },
  });
});

for (const status of ["stored", "changed"] as const)
  for (const order of ["after", "before"] as const)
    test(`FO12: the host's whole list holds the topic and waits for no save of its removal, and a ${status} ${order} that save says ${status === "stored" ? "that the topic is back" : "nothing more of it"}`, () => {
      const run = takenOffWhileAsked();
      const saves = run.host.saved.length;
      run.host.whole(run.rig, [marked("T"), marked("U")]);
      expect(run.host.saved).toHaveLength(saves);
      expect(run.rig.last("list").request).toMatchObject({
        request: { start: true, whole: true, base: null, add: ["T", "U"] },
      });
      if (order === "after") {
        run.host.saveAll(run.rig);
        expect(run.host.options.changes).toEqual([marked("U")]);
        expect([...run.rig.state.follows.changes.keys()]).toEqual(["U"]);
      }
      const isBack = status === "stored";
      run.now = {
        ...list,
        log_id: "l2",
        topics: isBack ? ["T", "U"] : ["U"],
        taken_off: new Map(isBack ? [] : [[reason, ["T"]]]),
      };
      const answer = isBack ? { ...STORED, list: run.now } : { context_id: "c", list: run.now };
      run.rig.answer("list", { ...answer, status });
      run.host.saveAll(run.rig);
      const told = run.host.told();
      run.settle();
      expect(run.host.saved.flatMap(({ takenOff }) => takenOff)).toEqual([{ topic: "T", reason }]);
      expect(run.host.saved.flatMap(({ takenOn }) => takenOn)).toEqual(
        isBack ? [{ topic: "T", reason: "changed_elsewhere" }] : []
      );
      expect(run.host.told()).toEqual(told);
      const { options } = run.host;
      expect(options.changes).toEqual([]);
      expect(options.savedList?.topics).toEqual(isBack ? ["T", "U"] : ["U"]);
      expect(run.now.topics).toEqual(isBack ? ["T", "U"] : ["U"]);
      expect(run.added().filter((topic) => topic === "T")).toHaveLength(1);
    });
