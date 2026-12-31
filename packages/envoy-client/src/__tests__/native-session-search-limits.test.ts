import { expect, test } from "bun:test";
import { known, list, page, STORED, saveAll, withOptions } from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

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
