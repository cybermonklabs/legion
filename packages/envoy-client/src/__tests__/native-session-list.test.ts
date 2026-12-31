import { expect, test } from "bun:test";
import type { SessionListResult, SessionMailPage } from "@legion/contracts/envoy-native";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  answerTo,
  beat,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  saves,
  session,
  withOptions,
} from "../../test/native/session-bench";
import { isHostAsked } from "../native/follows";
import { heartbeatFence, openCalls } from "../native/session";

test("FO1: presence readiness is followed by sign-in alone and then the first read", () => {
  const rig = new Rig().event({ kind: "time" });
  expect(rig.calls("list")).toHaveLength(0);
  rig.event({ kind: "up" }).run();
  expect(rig.calls("mail")).toHaveLength(0);
  expect(rig.last("list").request).toMatchObject({
    verb: "list",
    request: { start: true, add: [], whole: false },
  });
  rig.answer("list", { status: "stored", list, added: [], refused: [] });
  expect(rig.acts.some((act) => act.kind === "ready")).toBe(true);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      verb: "mail",
      request: expect.objectContaining({ after: new Map() }),
    })
  );
});

for (const refused of [false, true]) {
  test(`FO2: crash before ${refused ? "saving a refusal" : "the follow answer"} replays only the saved pending wish`, () => {
    const options = {
      isNew: false,
      changes: [{ id: "follow", topic: "T", kind: "follow" as const }],
    };
    const rig = withOptions(options).start();
    expect(rig.calls("list")[0]).toMatchObject({
      request: { request: { start: true, whole: false, add: [] } },
    });
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
    if (refused)
      rig.answer("list", {
        status: "stored",
        list,
        added: [],
        refused: [{ topic: "T", reason: "future_reason" }],
      });
    const restart = withOptions(options).start();
    expect(restart.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
    if (refused) {
      saveAll(restart);
      restart.answer("list", {
        status: "stored",
        list,
        added: [],
        refused: [{ topic: "T", reason: "future_reason" }],
      });
      expect(
        saves(restart).flatMap((act) => (act.kind === "save" ? act.news.refused : []))
      ).toEqual([{ topic: "T", reason: "future_reason" }]);
    }
  });
}

test("FO4: not-known whole recovery retries save after five seconds before signing in empty", () => {
  const rig = new Rig()
    .event({ kind: "up" })
    .run()
    .answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  expect(rig.acts.filter((act) => act.kind === "whole")).toHaveLength(1);
  rig.event({ kind: "whole", words: "not-known" }).run();
  const saving = saves(rig).at(-1);
  if (saving?.kind !== "save") throw new Error("no loss save");
  expect(saving.news.followsGone).toBe(true);
  expect(rig.calls("list")).toHaveLength(1);
  const before = saves(rig).length;
  rig.event({ kind: "save-failed", id: saving.id }).run().advance(4999);
  expect(saves(rig)).toHaveLength(before);
  rig.advance(5000);
  expect(saves(rig)).toHaveLength(before + 1);
  expect(rig.calls("list")).toHaveLength(1);
  rig.event({ kind: "saved", id: saving.id }).run();
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: true, add: [] },
  });
  rig.answer("list", STORED).answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
});

for (const isCrashed of [false, true]) {
  test(`FO5: a remembered list goes out after its mark is saved, and its gap says the follows slept${isCrashed ? ", also after a crash" : ""}`, () => {
    const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["T"] };
    const whole = { ...list, topics: ["T"] };
    let rig = withOptions({ isNew: false, changes: [], savedList }).event({ kind: "up" }).run();
    rig.answer("list", { status: "no_list", last_write: null });
    const mark = saves(rig).at(-1);
    if (mark?.kind !== "save") throw new Error("the mark is not saved");
    expect(mark.news.listWasAsked).toBe(true);
    expect(rig.calls("list")).toHaveLength(1);
    rig.event({ kind: "saved", id: mark.id }).run();
    expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: ["T"] } });
    rig.answer("list", { ...STORED, list: whole });
    if (isCrashed) {
      rig = withOptions({ isNew: false, changes: [], savedList, listWasAsked: true });
      rig
        .event({ kind: "up" })
        .run()
        .answer("list", { ...STORED, list: whole });
    }
    rig.answer("mail", page([], 0n, { gaps: [gap()] }));
    expect(rig.given()[0]).toMatchObject({ item: { kind: "gap", followsSlept: true } });
    giveGap(rig, "handled");
    reconnect(rig).answer("mail", page([], 0n));
    expect(rig.given()).toHaveLength(1);
  });
}

for (const crashed of [false, true]) {
  test(`FO5: slept-topic gap ${crashed ? "after restart" : "after whole storage"} retains its durable association`, () => {
    let rig = new Rig()
      .event({ kind: "up" })
      .run()
      .answer("list", { status: "no_list", last_write: null });
    saveAll(rig);
    rig.event({ kind: "whole", words: [{ id: "t", topic: "T", kind: "follow" }] }).run();
    rig.answer("list", {
      status: "stored",
      list: { ...list, topics: ["T"] },
      added: [],
      refused: [],
    });
    if (crashed) rig = withOptions({ isNew: false, changes: [], listWasAsked: true }).start();
    rig.answer("mail", page([], 0n, { gaps: [gap()] }));
    expect(rig.given()[0]).toMatchObject({ item: { kind: "gap", followsSlept: true } });
    giveGap(rig, "handled");
    ack(rig);
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
  });
}

test("FO9: the first definite list answer retires every try and later wishes still go out", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  const first = rig.last("list");
  rig.advance(5000);
  const second = rig.last("list");
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "a", result: { status: "stored", list, added: [], refused: [] } },
    })
    .run();
  expect(openCalls(rig.state).has(first.call)).toBe(false);
  expect(openCalls(rig.state).has(second.call)).toBe(false);
  rig.event({ kind: "changes", changes: [{ id: "b", topic: "B", kind: "follow" }] }).run();
  const newest = rig.last("list");
  expect(newest.call).toBeGreaterThan(second.call);
  rig
    .event({
      kind: "answer",
      call: second.call,
      answer: { request_id: "b", result: { status: "stored", list, added: [], refused: [] } },
    })
    .run();
  expect(openCalls(rig.state).has(newest.call)).toBe(true);
});

test("FO10: stored lists and no_list reads repeat with growing pauses, never a loop", () => {
  const rig = new Rig().start();
  for (const [at, next] of [
    [0, 5000],
    [5000, 15000],
    [15000, 35000],
    [35000, 65000],
  ] as const) {
    rig.advance(at);
    const call = rig.last("mail");
    rig
      .event({
        kind: "answer",
        call: call.call,
        answer: { request_id: "x", refusal: { code: "no_list" } },
      })
      .run();
    rig.answer("list", { status: "stored", list, added: [], refused: [] });
    const calls = rig.calls("mail").length;
    rig.advance(next - 1);
    expect(rig.calls("mail")).toHaveLength(calls);
    rig.advance(next);
    expect(rig.calls("mail")).toHaveLength(calls + 1);
  }
});

test("FO10: an older definite no_list retires the repeat and begins one whole recovery", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "end", topic: "T", kind: "unfollow" }] }).run();
  const older = rig.last("list");
  rig.advance(5000);
  const newer = rig.last("list");
  const count = rig.calls("list").length;
  rig
    .event({
      kind: "answer",
      call: older.call,
      answer: { request_id: "older", result: { status: "no_list", last_write: null } },
    })
    .run();
  expect(openCalls(rig.state).has(newer.call)).toBe(false);
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(count + 1);
  const whole = rig.last("list");
  expect(whole.request).toMatchObject({ request: { whole: true } });
  rig
    .event({
      kind: "answer",
      call: newer.call,
      answer: { request_id: "newer", result: { status: "no_list", last_write: null } },
    })
    .run();
  expect(rig.last("list").call).toBe(whole.call);
});

test("FO11: service refusal news remains one durable save and does not hold back mail", () => {
  const rig = idle()
    .event({
      kind: "changes",
      changes: ["T1", "T2", "T3"].map((topic) => ({ id: topic, topic, kind: "follow" })),
    })
    .run();
  saveAll(rig);
  rig.answer("list", {
    status: "stored",
    list: { ...list, topics: ["T2", "T3"], leaves_out: [{ topic: "T2", what: ["future_gap"] }] },
    added: [],
    refused: [{ topic: "T1", reason: "future_reason", instead: "other" }],
  });
  const saving = saves(rig).at(-1);
  expect(saving).toMatchObject({
    news: {
      refused: [{ topic: "T1", reason: "future_reason", instead: "other" }],
      list: { leavesOut: [{ topic: "T2", what: ["future_gap"] }] },
    },
  });
  if (saving?.kind !== "save") throw new Error("no save");
  rig.event({ kind: "save-failed", id: saving.id }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  const count = rig.calls("list").length;
  rig.advance(5000);
  expect(rig.calls("list")).toHaveLength(count);
  rig.event({ kind: "saved", id: saving.id }).run();
  expect(rig.state.follows.changes.size).toBe(0);
});

for (const path of ["heartbeat", "later-list", "slow-save"] as const) {
  test(`FO12: taken-off through ${path} is saved once and only then acknowledged`, () => {
    const rig = idle();
    saveAll(rig);
    if (path === "later-list") {
      rig.event({ kind: "changes", changes: [{ id: "c", topic: "T3", kind: "follow" }] }).run();
      rig.answer("list", {
        status: "stored",
        list: { ...list, topics: ["T2", "T3"], taken_off: new Map([["future_reason", ["T1"]]]) },
        added: [],
        refused: [],
      });
    } else {
      const mail = { ...known(), taken_off: new Map([["future_reason", ["T1"]]]) };
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    }
    expect(saves(rig).flatMap((act) => (act.kind === "save" ? act.news.takenOff : []))).toEqual([
      { topic: "T1", reason: "future_reason" },
    ]);
    if (path === "slow-save") {
      rig.advance(600_000);
      expect(
        saves(rig).flatMap((act) => (act.kind === "save" ? act.news.takenOff : []))
      ).toHaveLength(1);
    }
    saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { saved: ["T1"], add: [] } });
  });
}

test("FO13: ending a topic does not filter its buffered or later stored copies", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 20 }, (_, at) => copy(at + 1))));
  rig.event({ kind: "changes", changes: [{ id: "end", topic: "T", kind: "unfollow" }] }).run();
  rig.answer("list", { status: "stored", list, added: [], refused: [] });
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(21) } }).run();
  for (let seq = 1; seq <= 16; seq++) rig.word(`m${seq}`, "handled");
  rig.answer("mail", page([copy(21)]));
  expect(messages(rig).slice(16)).toEqual(["m17", "m18", "m19", "m20", "m21"]);
});

for (const rights of [false, true]) {
  test(`FO15: ${rights ? "rights change" : "connection break"} repeats an unanswered first start alone`, () => {
    const rig = withOptions({ isNew: true, changes: [{ id: "t", topic: "T", kind: "follow" }] })
      .event({ kind: "up" })
      .run();
    if (rights) rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    else reconnect(rig);
    expect(rig.calls("list")).toHaveLength(2);
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, new_session: true, whole: false, add: [] },
    });
    expect(rig.calls("mail")).toHaveLength(0);
  });
}

test("FO17: a newer same-topic wish retains the oldest unanswered change time", () => {
  const rig = idle()
    .event({ kind: "changes", changes: [{ id: "a", topic: "T", kind: "follow" }] })
    .run();
  rig
    .advance(100_000)
    .event({ kind: "changes", changes: [{ id: "b", topic: "T", kind: "unfollow" }] })
    .run();
  rig.advance(120_000);
  expect(rig.acts).toContainEqual({
    kind: "tell",
    notice: { kind: "changes-silent", since: 0, topics: ["T"] },
  });
});

for (const start of ["change", "restart", "whole", "known-whole"] as const) {
  test(`FO17: ${start} later topic waits alone while mail and other topics continue`, () => {
    const pending = [
      { id: "a", topic: "A", kind: "follow" as const },
      { id: "b", topic: "B", kind: "follow" as const },
    ];
    const rig =
      start === "whole" || start === "known-whole"
        ? withOptions({
            isNew: false,
            changes: [],
            ...(start === "known-whole"
              ? {
                  savedList: {
                    at: { logId: "l1", listSeq: 1n, write: list.write },
                    topics: ["A", "B"],
                  },
                }
              : {}),
          })
            .event({ kind: "up" })
            .run()
            .answer("list", { status: "no_list", last_write: null })
        : withOptions({ isNew: false, changes: pending }).start();
    saveAll(rig);
    if (start === "whole") rig.event({ kind: "whole", words: pending }).run();
    rig.answer("list", {
      status: "stored",
      list: { ...list, list_id: "later-list", topics: ["B"] },
      added: [],
      refused: [],
      later: { topics: ["A"], retry_after_ms: 30_000 },
    });
    expect(rig.state.follows.firstList).toBeDefined();
    const made = saves(rig).flatMap((act) => (act.kind === "save" ? (act.news.changes ?? []) : []));
    if (start === "known-whole")
      expect(made).toEqual([{ id: "later-list/A", topic: "A", kind: "follow" }]);
    if (rig.calls("mail").length > 0) rig.answer("mail", page());
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
    expect(messages(rig)).toEqual(["m1"]);
    rig.advance(29_999);
    const count = rig.calls("list").length;
    rig.advance(30_000);
    expect(rig.calls("list")).toHaveLength(count + 1);
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["A"] } });
  });
}

test("FO18: late heartbeat, rights and changes cannot revive an ended session", () => {
  const rig = idle();
  const fence = heartbeatFence(rig.state, rig.now);
  rig.event({ kind: "end", withinMs: 5000 }).run();
  const call = rig.last("list");
  rig
    .event({
      kind: "answer",
      call: call.call,
      answer: { request_id: "end", result: { status: "ended" } },
    })
    .run();
  const count = rig.calls("list").length;
  rig.event({ kind: "heartbeat", fence, mail: { ...known(), list_seq: null } });
  rig
    .event({ kind: "rights" })
    .event({ kind: "up" })
    .event({ kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] })
    .run();
  expect(rig.calls("list")).toHaveLength(count);
});

test("FO4: a changed list below its own base asks the host for the whole list without telling it a topic is gone", () => {
  const high = { ...list, list_seq: 9_000_000n, topics: ["T", "U"] };
  const rig = withOptions({
    isNew: false,
    changes: [],
    savedList: {
      at: { logId: "l1", listSeq: 9_000_000n, write: list.write },
      topics: ["T", "U"],
    },
  })
    .event({ kind: "up" })
    .run();
  rig.answer("list", { ...STORED, list: high }).answer("mail", page());
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "end-U", topic: "U", kind: "unfollow" }] }).run();
  expect(rig.last("list").request).toMatchObject({
    request: {
      start: false,
      base: { log_id: "l1", list_seq: 9_000_000n },
    },
  });
  const before = rig.acts.length;
  rig.answer("list", {
    status: "changed",
    context_id: "c",
    list: { ...list, list_seq: 12n, topics: ["U"] },
  });
  expect(
    rig.acts.slice(before).flatMap((act) => (act.kind === "save" ? act.news.takenOff : []))
  ).toEqual([]);
  expect(rig.acts.slice(before).filter((act) => act.kind === "whole")).toHaveLength(1);
  rig
    .event({
      kind: "whole",
      words: [
        { id: "t", topic: "T", kind: "follow" },
        { id: "u", topic: "U", kind: "follow" },
      ],
    })
    .run();
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: {
      start: false,
      whole: false,
      base: { log_id: "l1", list_seq: 12n },
      add: ["T"],
      remove: ["U"],
    },
  });
});

test("FO17: a restarted program signs in before retrying its unanswered later topic", () => {
  const rig = withOptions({ isNew: false, changes: [{ id: "a", topic: "A", kind: "follow" }] });
  rig.event({ kind: "up" }).run();
  expect(rig.calls("list")).toHaveLength(1);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", STORED).answer("mail", page());
  rig.answer("list", { ...STORED, later: { topics: ["A"], retry_after_ms: 30_000 } });
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
});

test("FO5: a first page that names only a gap which the host has saved already ends the mark", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["T"] };
  const whole = { ...list, topics: ["T"] };
  const rig = withOptions({ isNew: false, changes: [], savedList }).event({ kind: "up" }).run();
  rig.answer("list", { ...STORED, list: whole }).answer("mail", page([], 0n, { gaps: [gap()] }));
  saveAll(rig);
  giveGap(rig, "handled");
  expect(rig.state.mailbox.savedGaps).toEqual([gapIdOf(gap())]);
  const mail = { ...known(), list_seq: null };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  rig.answer("list", { ...STORED, list: { ...whole, list_seq: 2n } });
  saveAll(rig);
  const back = { ...known(1n), list_seq: 2n, gaps: true };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: back }).run();
  const before = rig.given().length;
  rig.answer("mail", page([copy(1)], 1n, { gaps: [gap()] }));
  expect(rig.given().slice(before)).toMatchObject([{ item: { kind: "message" } }]);
  expect(saves(rig).at(-1)?.news.listAskIsOver).toBe(true);
});

test("FO4: while the save of the recovered list fails, nothing signs in and no page can end the mark", () => {
  const savedList = {
    at: { logId: "l1", listSeq: 9_000_000n, write: list.write },
    topics: ["T", "U"],
  };
  const lower = {
    status: "changed",
    context_id: "c",
    list: { ...list, list_seq: 12n, topics: ["U"] },
  };
  const rig = withOptions({ isNew: false, changes: [], savedList }).event({ kind: "up" }).run();
  rig.answer("list", lower).event({
    kind: "whole",
    words: [
      { id: "t", topic: "T", kind: "follow" },
      { id: "u", topic: "U", kind: "follow" },
    ],
  });
  rig.run();
  const calls = () => rig.calls("list").length + rig.calls("mail").length;
  const before = calls();
  for (let tries = 0; tries < 3; tries++) {
    const id = rig.state.saving?.id;
    if (id === undefined) throw new Error("no save is open");
    expect(saves(rig).at(-1)).toMatchObject({
      news: { takenOn: [{ topic: "T", reason: "changed_elsewhere" }], takenOff: [] },
    });
    rig.event({ kind: "save-failed", id }).run();
    rig.advance(rig.now + 5000);
  }
  expect(calls()).toBe(before);
  saveAll(rig);
  expect(rig.calls("list").length + rig.calls("mail").length).toBe(before + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: false, base: { log_id: "l1", list_seq: 12n } },
  });
});

const HIGH_LIST = { ...list, list_seq: 9_000_000n, topics: ["T"] };
const earlyPage = (): SessionMailPage => page([copy(1)], 1n, { gaps: [gap()] });

function readBefore(answer: SessionListResult): { readonly rig: Rig; readonly early: number } {
  const at = { logId: "l1", listSeq: HIGH_LIST.list_seq, write: list.write };
  const rig = withOptions({ isNew: false, changes: [], savedList: { at, topics: ["T"] } });
  rig
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: HIGH_LIST });
  const early = rig.last("mail").call;
  rig.event({ kind: "changes", changes: [{ id: "v", topic: "V", kind: "follow" }] }).run();
  rig.answer("list", answer);
  saveAll(rig);
  return { rig, early };
}

function answerRead(rig: Rig, call: number): void {
  rig.event({ kind: "answer", call, answer: { request_id: `${call}`, result: earlyPage() } }).run();
}

test("FO6: a page asked for before no_list is not the first one after the whole list", () => {
  const { rig, early } = readBefore({ status: "no_list", last_write: null });
  answerRead(rig, early);
  expect(rig.given()).toEqual([]);
  expect(rig.state.follows.listWasAsked).toBe(true);
  saveAll(rig);
  rig.answer("list", { ...STORED, list: { ...HIGH_LIST, list_seq: 9_000_001n } });
  saveAll(rig);
  expect(rig.last("mail").call).toBeGreaterThan(early);
  rig.answer("mail", earlyPage());
  expect(rig.given()[0]?.item).toEqual({ kind: "gap", gap: gap(), followsSlept: true });
  giveGap(rig, "handled");
  expect(messages(rig)).toEqual(["m1"]);
});

test("LO11: a lower list that asks the host leaves an open page, the first list and the sign-in as they are", () => {
  const { rig, early } = readBefore({
    status: "changed",
    context_id: "c",
    list: { ...list, list_seq: 12n, topics: [] },
  });
  expect(isHostAsked(rig.state.follows)).toBe(true);
  answerRead(rig, early);
  expect(rig.given()[0]?.item).toEqual({ kind: "gap", gap: gap() });
  giveGap(rig, "handled");
  expect(messages(rig)).toEqual(["m1"]);
  rig.event({ kind: "whole", words: [{ id: "t", topic: "T", kind: "follow" }] }).run();
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 12n }, add: ["T", "V"] },
  });
  expect(rig.state.follows).toMatchObject({
    firstList: { list_seq: HIGH_LIST.list_seq },
    listWasAsked: false,
  });
});

test("rule 13: a restart whose whole list hears changed signs in on the other list before it reads", () => {
  const savedList = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] };
  const rig = withOptions({ changes: [], isNew: false, savedList }).event({ kind: "up" }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  const other = { ...list, list_seq: 12n, topics: ["T"] };
  rig.answer("list", { status: "changed", context_id: "c", list: other });
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(3);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: false, base: { log_id: "l1", list_seq: 12n }, add: [] },
  });
  expect(rig.calls("mail")).toEqual([]);
  rig.answer("list", { ...STORED, list: { ...other, list_seq: 13n } });
  expect(rig.calls("mail")).toHaveLength(1);
});

test("rule 13: no_list again and again to the whole list repeats it at once and then with growing pauses, and asks nobody", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["T"] };
  const rig = withOptions({ changes: [], isNew: false, savedList }).event({ kind: "up" }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  const { request } = rig.last("list");
  expect(request).toMatchObject({ request: { start: true, whole: true, add: ["T"] } });
  for (const pause of [0, 5_000, 10_000, 20_000, 30_000, 30_000]) {
    const { now } = rig;
    const count = rig.calls("list").length;
    rig.answer("list", { status: "no_list", last_write: null });
    if (pause > 0) rig.advance(now + pause - 1);
    if (pause > 0) expect(rig.calls("list")).toHaveLength(count);
    rig.advance(now + pause);
    expect(rig.calls("list")).toHaveLength(count + 1);
    expect(rig.last("list").request).toEqual(request);
  }
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
});

const asked = (rig: Rig) => rig.last("list").request.request;
const wish = (rig: Rig, id: string, topic: string, kind: "follow" | "unfollow" = "follow") =>
  rig.event({ kind: "changes", changes: [{ id, topic, kind }] }).run();

/** The next list with these topics beside T is stored. */
function stores(rig: Rig, more: readonly string[] = []) {
  const list_seq = (rig.state.follows.base?.list_seq ?? 1n) + 1n;
  rig.answer("list", { ...STORED, list: { ...list, list_seq, topics: ["T", ...more] } });
  saveAll(rig);
}

/** An ordinary list hears `no_list`, and the whole list that follows it is stored. */
function loses(rig: Rig, more: readonly string[] = []) {
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  expect(asked(rig)).toMatchObject({ whole: true });
  stores(rig, more);
}

function lostList() {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["T"] };
  const rig = withOptions({ changes: [], isNew: false, savedList }).event({ kind: "up" }).run();
  stores(rig);
  return rig;
}

test.each([
  ["follow", "A"],
  ["unfollow", "T"],
] as const)(
  "rule 7: a wish to %s that hears no_list again and again waits longer each time, and the whole list goes at once",
  (kind, topic) => {
    const rig = lostList().answer("mail", page());
    wish(rig, "w1", topic, kind);
    loses(rig);
    for (const pause of [5_000, 10_000, 20_000, 30_000, 30_000]) {
      expect(asked(rig)).toMatchObject({ whole: false });
      const { now } = rig;
      loses(rig);
      const count = rig.calls("list").length;
      expect(rig.advance(now + pause - 1).calls("list")).toHaveLength(count);
      expect(rig.advance(now + pause).calls("list")).toHaveLength(count + 1);
    }
  }
);

test("rule 7: such pauses begin anew once a removal has ended the last wish and nothing is left to send", () => {
  const rig = lostList();
  const changes = [{ id: "w1", topic: "A", kind: "follow", wasFollowed: true }] as const;
  rig.event({ kind: "changes", changes }).run();
  loses(rig);
  loses(rig);
  const taken_off = new Map([["project_removed", ["A"]]]);
  beat(rig, { ...known(), list_seq: rig.state.follows.base?.list_seq ?? 0n, taken_off });
  saveAll(rig);
  expect(asked(rig.advance(5_000))).toMatchObject({ add: [], saved: ["A"] });
  stores(rig);
  wish(rig, "w2", "B");
  loses(rig);
  expect(asked(rig)).toMatchObject({ add: ["B"], whole: false });
});

test("rule 7: such pauses begin anew once the last wish has found no room and nothing is left to send", () => {
  const rig = lostList();
  wish(rig, "w1", "A");
  loses(rig);
  loses(rig);
  expect(asked(rig.advance(5_000))).toMatchObject({ add: ["A"], whole: false });
  answerTo(rig, rig.last("list"), { refusal: { code: "list_too_large" } });
  saveAll(rig);
  expect(rig.state.follows.changes.size).toBe(0);
  wish(rig, "w2", "B");
  loses(rig);
  expect(asked(rig)).toMatchObject({ add: ["B"], whole: false });
});

test("rule 7: such pauses begin anew once a change is stored, also with another one still to send", () => {
  const rig = lostList();
  wish(rig, "w1", "A");
  loses(rig);
  loses(rig);
  wish(rig.advance(5_000), "w2", "B");
  stores(rig, ["A"]);
  expect(asked(rig)).toMatchObject({ add: ["B"], whole: false });
  loses(rig, ["A"]);
  expect(asked(rig)).toMatchObject({ add: ["B"], whole: false });
});

test.each([
  ["the whole list", (rig: Rig) => stores(rig)],
  [
    "the sign-in after a whole list that found another one",
    (rig: Rig) => {
      const other = { ...list, list_seq: 20n, topics: ["T"] };
      rig.answer("list", { status: "changed", context_id: "c", list: other });
      saveAll(rig);
      expect(asked(rig)).toMatchObject({ start: true, whole: false });
      stores(rig);
    },
  ],
] as const)(
  "rule 7: the pause of a wish after no_list counts from the time at which %s is stored",
  (_, recovers) => {
    const rig = lostList();
    wish(rig, "w1", "A");
    loses(rig);
    rig.answer("list", { status: "no_list", last_write: null });
    saveAll(rig);
    recovers(rig.advance(4_000));
    const sent = rig.calls("list").length;
    expect(rig.advance(8_999).calls("list")).toHaveLength(sent);
    expect(asked(rig.advance(9_000))).toMatchObject({ start: false, add: ["A"] });
  }
);

const beatOf = (rig: Rig, other: object) =>
  beat(rig, { ...known(), list_seq: rig.state.follows.base?.list_seq ?? null, ...other });

test.each([
  ["a heartbeat of another log", "l2", (rig: Rig) => beatOf(rig, { log_id: "l2" })],
  [
    "a heartbeat that asks for the replaced sessions",
    "l1",
    (rig: Rig) => beatOf(rig, { replaces_wanted: true }),
  ],
  [
    "the no_list of a read",
    "l1",
    (rig: Rig) =>
      beatOf(rig, { newest: new Map([[session, 1n]]) }).event({
        kind: "answer",
        call: rig.last("mail").call,
        answer: { request_id: "r", refusal: { code: "no_list" } },
      }),
  ],
] as const)(
  "rule 7: a wish that waits after no_list holds back no sign-in for %s, and keeps its own time",
  (_, log_id, needs) => {
    const rig = lostList().answer("mail", page());
    wish(rig, "w1", "A");
    loses(rig);
    loses(rig);
    loses(rig.advance(5_000));
    const sent = rig.calls("list").length;
    needs(rig.advance(7_000)).run();
    expect(rig.calls("list")).toHaveLength(sent + 1);
    expect(asked(rig)).toMatchObject({ start: true, whole: false, add: [] });
    rig.answer("list", { ...STORED, list: { ...list, log_id, list_seq: 9n, topics: ["T"] } });
    saveAll(rig);
    expect(rig.advance(14_999).calls("list")).toHaveLength(sent + 1);
    expect(asked(rig.advance(15_000))).toMatchObject({ start: false, add: ["A"] });
  }
);

test("rule 7: a whole list that hears no_list itself does not lengthen the pause of the wish behind it", () => {
  const rig = lostList();
  wish(rig, "w1", "A");
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  for (const at of [5_000, 15_000]) {
    rig.answer("list", { status: "no_list", last_write: null });
    saveAll(rig);
    expect(asked(rig.advance(at))).toMatchObject({ whole: true });
  }
  stores(rig);
  expect(asked(rig)).toMatchObject({ add: ["A"], whole: false });
});
