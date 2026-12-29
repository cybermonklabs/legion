import { expect, test } from "bun:test";
import type { SessionMailOptions } from "../native/follows";
import { heartbeatFence, newSession } from "../native/session";
import { copy, list, page, Rig, session } from "./native-session.test";
import {
  ack,
  currentReceipt,
  gap,
  giveGap,
  idle,
  messages,
  reconnect,
} from "./native-session-cases.test";
import { known } from "./native-session-step.test";

function withOptions(options: SessionMailOptions): Rig {
  const rig = new Rig();
  rig.state = newSession({ session, options, capabilities: ["steer"] });
  return rig;
}
function saves(rig: Rig) {
  return rig.acts.filter((act) => act.kind === "save");
}
function saveAll(rig: Rig): void {
  while (rig.state.saving !== undefined) {
    const id = rig.state.saving.id;
    rig.event({ kind: "saved", id }).run();
  }
}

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
  const rig = new Rig().event({ kind: "up" }).run().answer("list", { status: "no_list" });
  expect(rig.acts.filter((act) => act.kind === "whole")).toHaveLength(1);
  rig.event({ kind: "whole", words: "not-known" }).run();
  const saving = saves(rig).at(-1);
  if (saving?.kind !== "save") throw new Error("no loss save");
  expect(saving.news.followsGone).toBe(true);
  expect(rig.calls("list")).toHaveLength(1);
  rig.event({ kind: "save-failed", id: saving.id }).run().advance(4999);
  expect(saves(rig)).toHaveLength(1);
  rig.advance(5000);
  expect(saves(rig)).toHaveLength(2);
  expect(rig.calls("list")).toHaveLength(1);
  rig.event({ kind: "saved", id: saving.id }).run();
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: true, add: [] },
  });
});

for (const crashed of [false, true]) {
  test(`FO5: slept-topic gap ${crashed ? "after restart" : "after whole storage"} retains its durable association`, () => {
    let rig = new Rig().event({ kind: "up" }).run().answer("list", { status: "no_list" });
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
    expect(currentReceipt(rig).gaps).toEqual([gap()]);
  });
}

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
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail }).run();
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail }).run();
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
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, new_session: true, whole: false, add: [] },
    });
    expect(rig.calls("mail")).toHaveLength(0);
  });
}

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
              ? { savedList: { at: { logId: "l1", listSeq: 1n }, topics: ["A", "B"] } }
              : {}),
          })
            .event({ kind: "up" })
            .run()
            .answer("list", { status: "no_list" })
        : withOptions({ isNew: false, changes: pending }).start();
    if (start === "whole") rig.event({ kind: "whole", words: pending }).run();
    saveAll(rig);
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

export { saveAll, saves, withOptions };
