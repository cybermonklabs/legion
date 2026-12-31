import { expect, test } from "bun:test";
import { known, list, page, STORED, saveAll, withOptions } from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

test("LO12.2: a null heartbeat queries the saved base without start before no_list owes recovery", () => {
  const rig = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 90211n, write: list.write }, topics: ["T"] },
  })
    .event({ kind: "up" })
    .run();
  rig
    .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T"] } })
    .answer("mail", page());
  saveAll(rig);
  const fence = heartbeatFence(rig.state, rig.now);
  for (let n = 0; n < 3; n++)
    rig.event({ kind: "heartbeat", fence, mail: { ...known(), list_seq: null } }).run();
  expect(rig.calls("list")).toHaveLength(2);
  expect(rig.last("list").request).toMatchObject({
    request: {
      start: false,
      whole: false,
      base: { log_id: "l1", list_seq: 90211n },
      add: [],
      remove: [],
    },
  });
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: {
      start: true,
      whole: true,
      base: { log_id: "l1", list_seq: 90211n },
      add: ["T"],
    },
  });
});
