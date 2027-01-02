import { describe, expect, test } from "bun:test";
import {
  ack,
  answerTo,
  beat,
  gap,
  giveGap,
  known,
  list,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  serve,
  under,
  withOptions,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";
import { listOnceSaved } from "../native/session-news";

const aList = { ...list, list_seq: 90211n, topics: ["T"] };
const old = { ...list, list_seq: 90180n, topics: [] };

test("LO12.1: the unchanged older program sends nothing before the newer program recovers its lost list", () => {
  const a = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 90211n, write: list.write }, topics: ["T"] },
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: aList })
    .answer("mail", page());
  const b = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 90180n, write: list.write }, topics: [] },
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: old })
    .answer("mail", page());
  saveAll(a);
  saveAll(b);
  b.event({
    kind: "heartbeat",
    fence: heartbeatFence(b.state, b.now),
    mail: { ...known(), list_seq: 90180n },
  }).run();
  expect(b.calls("list")).toHaveLength(1);
  a.event({
    kind: "heartbeat",
    fence: heartbeatFence(a.state, a.now),
    mail: { ...known(), list_seq: 90180n },
  }).run();
  expect(a.last("list").request).toMatchObject({
    request: { start: false, base: { log_id: "l1", list_seq: 90211n }, add: [] },
  });
  a.answer("list", { status: "no_list", last_write: null });
  saveAll(a);
  expect(a.last("list").request).toMatchObject({
    request: { start: true, whole: true, base: { log_id: "l1", list_seq: 90211n }, add: ["T"] },
  });
  const count = a.calls("list").length;
  for (const list_seq of [90180n, null, 90212n])
    a.event({
      kind: "heartbeat",
      fence: heartbeatFence(a.state, a.now),
      mail: { ...known(), list_seq },
    }).run();
  expect(a.calls("list")).toHaveLength(count);
  a.answer("list", { ...STORED, list: { ...aList, list_seq: 90212n } });
  saveAll(a);
  a.event({
    kind: "heartbeat",
    fence: heartbeatFence(a.state, a.now),
    mail: { ...known(), list_seq: 90212n, gaps: true },
  }).run();
  a.answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(a.given()[0]?.item).toMatchObject({ kind: "gap", followsSlept: true });
  giveGap(a, "handled");
  expect(b.calls("list")).toHaveLength(1);
});

test("LO13.3: a saved-only request retries the acknowledgement on changed's returned base", () => {
  const taken_off = new Map([["closed", ["T"]]]);
  const rig = withOptions({ changes: [], isNew: false }).start().answer("mail", page());
  ack(rig);
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), taken_off },
    })
    .run();
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, add: [], saved: ["T"] },
  });
  rig.answer("list", {
    status: "changed",
    context_id: "c",
    list: { ...list, list_seq: 20n, taken_off },
  });
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: {
      start: false,
      whole: false,
      base: { log_id: "l1", list_seq: 20n },
      add: [],
      saved: ["T"],
    },
  });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 21n } });
  saveAll(rig);
  const count = rig.calls("list").length;
  rig.advance(120000);
  expect(rig.calls("list")).toHaveLength(count);
});

test("LO15.1: a null-base start receiving no_list uses one durable host whole callback", () => {
  const rig = withOptions({ changes: [], isNew: false }).event({ kind: "up" }).run();
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, base: null, whole: false },
  });
  rig.answer("list", { status: "no_list", last_write: null });
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(0);
  saveAll(rig);
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(1);
  rig.event({ kind: "whole", words: [{ id: "t", topic: "T", kind: "follow" }] }).run();
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, base: null, whole: true, add: ["T"] },
  });
  for (const list_seq of [90180n, 90211n, null])
    rig
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: { ...known(), log_id: "l2", list_seq },
      })
      .run();
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(1);
  rig.answer("list", { ...STORED, list: { ...list, log_id: "l2", list_seq: 3n, topics: ["T"] } });
  saveAll(rig);
  expect(rig.state.follows.savedList).toMatchObject({
    at: { logId: "l2", listSeq: 3n, write: list.write },
    topics: ["T"],
  });
  expect(rig.state.follows.changes.size).toBe(0);
});

test("FO3.1: simultaneous follows reconcile to both stored topics in both host records", () => {
  const hostA = new SessionRecord({ changes: [], isNew: false });
  const hostB = new SessionRecord({ changes: [], isNew: false });
  const a = hostA.start().answer("list", STORED).answer("mail", page());
  const b = hostB.start().answer("list", STORED).answer("mail", page());
  hostA.saveAll(a);
  hostB.saveAll(b);
  hostA.change(a, [{ id: "t", topic: "T", kind: "follow" }]);
  hostB.change(b, [{ id: "u", topic: "U", kind: "follow" }]);
  expect(a.last("list").request).toMatchObject({ request: { base: { list_seq: 1n }, add: ["T"] } });
  expect(b.last("list").request).toMatchObject({ request: { base: { list_seq: 1n }, add: ["U"] } });
  const first = serve(a, list);
  hostA.saveAll(a);
  serve(b, first);
  hostB.saveAll(b);
  expect(b.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 2n }, add: ["U"], remove: [] },
  });
  const both = serve(b, first);
  hostB.saveAll(b);
  expect(both.topics).toEqual(["T", "U"]);
  a.event({
    kind: "heartbeat",
    fence: heartbeatFence(a.state, a.now),
    mail: { ...known(), list_seq: 3n },
  }).run();
  serve(a, both);
  hostA.saveAll(a);
  for (const [host, rig] of [
    [hostA, a],
    [hostB, b],
  ] as const) {
    expect(listOnceSaved(rig.state.follows)?.topics).toEqual(["T", "U"]);
    expect(host.options.savedList?.topics).toEqual(["T", "U"]);
    expect(host.options.changes).toEqual([]);
  }
});

describe("rule 7: another program stores a list before each try of ours", () => {
  let seq = 1n;
  const newer = (off: readonly string[] = []) => {
    seq += 1n;
    const taken_off = new Map(off.length > 0 ? [["private_project", off]] : []);
    return { status: "changed", context_id: "c", list: { ...list, list_seq: seq, taken_off } };
  };
  const changed = (rig: Rig, off?: readonly string[]) => {
    rig.answer("list", newer(off));
    saveAll(rig);
    return rig.calls("list").length;
  };
  const follows = (rig: Rig, topic: string) =>
    rig.event({ kind: "changes", changes: [{ id: topic, topic, kind: "follow" }] }).run();
  const waits = (rig: Rig, ms: number) => {
    const sent = rig.calls("list").length;
    const from = rig.now;
    expect(rig.advance(from + ms - 1).calls("list")).toHaveLength(sent);
    expect(rig.advance(from + ms).calls("list")).toHaveLength(sent + 1);
  };

  function followed() {
    const rig = new Rig().start().answer("mail", page());
    ack(rig);
    saveAll(rig);
    return follows(rig, "T");
  }

  test("the first retry goes at once, the next ones with growing pauses, until the list is stored", () => {
    const rig = followed();
    expect(changed(rig)).toBe(3);
    for (const ms of [5_000, 10_000, 20_000, 30_000, 30_000]) {
      changed(rig);
      waits(rig, ms);
    }
    follows(rig, "U");
    const stored = { ...list, list_seq: seq + 1n, topics: ["T"] };
    rig.answer("list", { ...STORED, list: stored, added: ["T"] });
    saveAll(rig);
    const sent = rig.calls("list").length;
    expect(changed(rig)).toBe(sent + 1);
  });

  test("a sign-in that is stored after two tries ends the row, also where a follow comes with that answer", () => {
    const rig = new Rig().event({ kind: "up" }).run();
    changed(rig);
    changed(rig);
    waits(rig, 5_000);
    const { call } = rig.last("list");
    const result = { ...STORED, list: { ...list, list_seq: seq + 1n } };
    rig.event({ kind: "answer", call, answer: { request_id: "x", result } });
    saveAll(follows(rig, "T"));
    const sent = rig.calls("list").length;
    expect(changed(rig)).toBe(sent + 1);
  });

  test("a sign-in is spaced out as well, and a new connection does not shorten its pause", () => {
    const rig = new Rig().event({ kind: "up" }).run();
    expect(changed(rig)).toBe(2);
    changed(rig);
    waits(rig, 5_000);
    changed(rig);
    reconnect(rig.advance(rig.now + 4_000));
    waits(rig, 6_000);
  });

  test("the pauses go on where each such answer is followed by a new connection, or by a token with its rights", () => {
    for (const hasToken of [false, true]) {
      const rig = followed();
      const sent: number[] = [];
      for (let n = 0; n < 6; n += 1) {
        const lists = rig.calls("list").length;
        const context_id = hasToken ? `c${n}` : under.context_id;
        rig.answer("list", { ...newer(), context_id });
        saveAll(rig);
        if (!hasToken) reconnect(rig);
        while (rig.calls("list").length === lists) {
          if (rig.state.follows.under.signingIn !== undefined) {
            const own = { ...under, context_id };
            rig.event({ kind: "signed-in-again" }).event({ kind: "rights", under: own });
            rig.event({ kind: "up", under: own }).run();
            saveAll(rig);
          } else rig.advance(rig.at ?? Infinity);
        }
        sent.push(rig.now);
      }
      expect(sent).toEqual([0, 5_000, 15_000, 35_000, 65_000, 95_000]);
    }
  });

  test("a retry that has no answer goes again after ten seconds", () => {
    const rig = followed();
    for (const ms of [0, 5_000, 10_000]) {
      changed(rig);
      rig.advance(rig.now + ms);
    }
    waits(rig, 10_000);
  });

  test("lists that are only taken over leave no pause for a wish that comes later", () => {
    const rig = new Rig().start().answer("mail", page());
    ack(rig);
    saveAll(rig);
    for (let n = 0; n < 4; n++) {
      const mail = { ...known(), list_seq: seq + 1n };
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
      expect(changed(rig)).toBe(n + 2);
    }
    const sent = follows(rig, "T").calls("list").length;
    expect(sent).toBe(6);
    expect(changed(rig)).toBe(sent + 1);
  });

  const closes = (rig: Rig) =>
    answerTo(rig, rig.last("list"), {
      refusal: { code: "unavailable", retry_after_ms: 60_000 },
    });
  const hears = (rig: Rig, off: readonly string[]) =>
    beat(rig, { ...known(), list_seq: seq, taken_off: new Map([["private_project", off]]) });

  function overtaken() {
    const rig = followed();
    seq += 1n;
    const stored = { ...list, list_seq: seq, topics: ["T"] };
    rig.answer("list", { ...STORED, list: stored, added: ["T"] });
    saveAll(rig);
    saveAll(hears(rig, ["T"]));
    expect(rig.last("list").request).toMatchObject({ request: { saved: ["T"] } });
    for (const ms of [0, 5_000, 10_000]) {
      changed(rig, ["T"]);
      rig.advance(rig.now + ms);
    }
    return rig;
  }

  test("a list that has nothing left to send leaves no pause to the next one", () => {
    const rig = overtaken();
    changed(rig, ["T"]);
    const sent = rig.calls("list").length;
    rig.advance(rig.now + 2_000);
    expect(hears(rig, []).calls("list")).toHaveLength(sent);
    rig.advance(rig.now + 1_000);
    expect(follows(rig, "D").calls("list")).toHaveLength(sent + 1);
  });

  test("a follow that waits until its topic's removal is saved is still left to send, so the next list keeps its pause", () => {
    const rig = followed();
    changed(rig);
    const sent = rig.calls("list").length;
    rig.answer("list", newer(["T"]));
    expect(rig.state.saving).toBeDefined();
    saveAll(rig);
    expect(rig.calls("list")).toHaveLength(sent);
    waits(rig, 5_000);
    expect(rig.last("list").request).toMatchObject({ request: { add: ["T"] } });
  });

  test("so is a word about an earlier removal that waits until the new removal of its topic is saved", () => {
    const rig = new Rig().start().answer("mail", page());
    ack(rig);
    saveAll(rig);
    follows(rig, "A");
    saveAll(hears(rig, ["T"]));
    seq += 1n;
    const both = { ...list, list_seq: seq, topics: ["A", "T"] };
    rig.answer("list", { ...STORED, list: both });
    saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { saved: ["T"] } });
    changed(rig);
    const sent = rig.calls("list").length;
    rig.answer("list", newer(["T"]));
    saveAll(rig);
    expect(rig.calls("list")).toHaveLength(sent);
    waits(rig, 5_000);
  });

  test("the pause of a try without an answer stays, though nothing is left to send", () => {
    const rig = overtaken();
    const sent = rig.calls("list").length;
    expect(hears(rig, []).calls("list")).toHaveLength(sent);
    expect(follows(rig, "D").calls("list")).toHaveLength(sent);
    waits(rig, 10_000);
  });

  test("a wait that the service has named stays, though nothing is left to send", () => {
    const rig = overtaken();
    closes(rig);
    const sent = rig.calls("list").length;
    hears(rig, []);
    expect(follows(rig, "D").calls("list")).toHaveLength(sent);
    waits(rig, 60_000);
  });

  test("so does one that a newer try has heard before the older one was overtaken", () => {
    const rig = overtaken();
    const older = rig.last("list");
    rig.advance(rig.now + 10_000);
    expect(rig.last("list").call).toBeGreaterThan(older.call);
    closes(rig);
    answerTo(rig, older, { result: newer() });
    saveAll(rig);
    const sent = rig.calls("list").length;
    hears(rig, []);
    expect(follows(rig, "D").calls("list")).toHaveLength(sent);
    waits(rig, 60_000);
  });

  test("a wait that the service has named outlives the pause of an overtaken try, also on a new connection", () => {
    const rig = followed();
    changed(rig);
    const older = rig.last("list");
    rig.advance(rig.now + 10_000);
    expect(rig.last("list").call).toBeGreaterThan(older.call);
    closes(rig);
    answerTo(rig, older, { result: newer() });
    saveAll(rig);
    const sent = rig.calls("list").length;
    expect(reconnect(rig).calls("list")).toHaveLength(sent);
    waits(rig, 60_000);
  });
});
