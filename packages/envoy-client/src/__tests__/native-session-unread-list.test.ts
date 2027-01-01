import { expect, test } from "bun:test";
import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { copy, gap, known, list, page, type Rig } from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { stored } from "../../test/native/session-rights-bench";
import { heartbeatFence } from "../native/session";

const HOUR = 3_600_000;

test("HB11.4: direct mail that is handled after a list nobody has read moves neither time, also after that list is lost", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: [] };
  const host = new SessionRecord({ changes: [], isNew: false, savedList });
  const kept = () => [host.confirmed, ...host.nothingMissingAt.values()];
  const beat = (
    rig: Rig,
    sentAt: number,
    mail: Extract<HeartbeatMail, { readonly state: "known" }>
  ) => rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, sentAt), mail }).run();
  const direct = (rig: Rig, seq: number, list_seq: bigint) => {
    const live = { mailbox_id: "m1", copy: copy(seq, { list_seq }) };
    rig.event({ kind: "live", own: true, live }).run();
    host.handle(rig, `m${seq}`);
  };
  const rig = host
    .start(8 * HOUR)
    .answer("list", stored(2n))
    .answer("mail", page());
  host.saveAll(rig);
  direct(beat(rig, 9 * HOUR, { ...known(), list_seq: 2n }), 1, 2n);
  expect(kept()).toEqual([9 * HOUR, 9 * HOUR]);
  host.change(rig, [{ id: "t", topic: "T", kind: "follow" }]);
  rig.answer("list", { ...stored(3n), list: { ...list, list_seq: 3n, topics: ["T"] } });
  host.saveAll(rig);
  beat(rig, 10 * HOUR, { ...known(1n), list_seq: 3n, list_read: false });
  direct(rig, 2, 3n);
  expect(kept()).toEqual([9 * HOUR, 9 * HOUR]);
  const again = host.start(11 * HOUR).answer("list", { status: "no_list", last_write: null });
  host.saveAll(again);
  again.answer("list", stored(4n)).answer("mail", page([copy(3)], 3n, { gaps: [gap()] }));
  host.saveAll(again);
  host.saveGap(again);
  host.handle(again, "m3");
  expect(kept()).toEqual([9 * HOUR, 9 * HOUR]);
});
