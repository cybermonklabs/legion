import { expect, test } from "bun:test";
import { known, list, page, saveAll, STORED, withOptions } from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

/** @internal 25: the search cannot reach a removed prior topic because its other program only stores existing or saved topics. */
test("search limit 25: a changed whole list waits for the restored-topic notice save before signing in", () => {
  const rig = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n }, topics: ["T"] },
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: { ...list, list_seq: 11n, topics: ["T"] } })
    .answer("mail", page());
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), log_id: "l2", list_seq: null },
    })
    .run()
    .answer("list", { status: "no_list" });
  rig
    .event({ kind: "whole", words: [{ id: "t", topic: "T", kind: "follow", wasFollowed: true }] })
    .run();
  saveAll(rig);
  const calls = rig.calls("list").length;
  rig.answer("list", {
    status: "changed",
    context_id: "c",
    list: { ...list, log_id: "l2", list_seq: 3n, topics: ["U"] },
  });
  const saved = rig.acts.filter((act) => act.kind === "save").at(-1);
  expect(saved?.news.takenOn).toContainEqual({ topic: "T", reason: "changed_elsewhere" });
  expect(rig.calls("list")).toHaveLength(calls);
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: false } });
});

/** @internal 56: the search cannot detect a skipped first gap demand because reconciliation repairs the base before its next healing heartbeat. */
test("search limit 56: gaps beside a lower list number demand a read without another heartbeat", () => {
  const rig = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 90211n }, topics: ["T"] },
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T"] } })
    .answer("mail", page());
  saveAll(rig);
  const reads = rig.calls("mail").length;
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 90180n, gaps: true },
    })
    .run()
    .answer("list", {
      status: "changed",
      context_id: "c",
      list: { ...list, list_seq: 90300n, topics: ["T"] },
    });
  saveAll(rig);
  expect(rig.calls("mail")).toHaveLength(reads + 1);
});

/** @internal 57: the search cannot reach same-log null with an unowed start: its restores retain a list or already owe a start for a new store identity. */
test("search limit 57: a null heartbeat queries the saved base without starting again", () => {
  const rig = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 90211n }, topics: ["T"] },
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T"] } })
    .answer("mail", page());
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: null },
    })
    .run();
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { log_id: "l1", list_seq: 90211n } },
  });
});
