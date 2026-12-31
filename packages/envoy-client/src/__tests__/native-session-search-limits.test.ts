import { expect, test } from "bun:test";
import { known, list, page, STORED, saveAll, withOptions } from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

/** @internal 56: the search cannot detect a skipped first gap demand because reconciliation repairs the base before its next healing heartbeat. */
test("search limit 56: gaps beside a lower list number demand a read without another heartbeat", () => {
  const rig = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 90211n, write: list.write }, topics: ["T"] },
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
      fence: heartbeatFence(rig.state, rig.now),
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
    savedList: { at: { logId: "l1", listSeq: 90211n, write: list.write }, topics: ["T"] },
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T"] } })
    .answer("mail", page());
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), list_seq: null, list_write: null },
    })
    .run();
  expect(rig.last("list").request).toMatchObject({
    request: {
      start: false,
      whole: false,
      base: { log_id: "l1", list_seq: 90211n, write: list.write },
    },
  });
});
