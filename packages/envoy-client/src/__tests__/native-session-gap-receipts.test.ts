import { expect, test } from "bun:test";
import { heartbeatFence } from "../native/session";
import { copy, page, Rig, session } from "./native-session.test";
import { ack, currentReceipt, gap, giveGap, messages } from "./native-session-cases.test";
import { known } from "./native-session-step.test";

test("GP1: one gap-only receipt restores every standing mailbox place", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(1n), gaps: true },
    })
    .run();
  rig.answer("mail", page([], 1n, { gaps: [gap()] }));
  giveGap(rig, "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 1n, log_seq: 10n, log_id: "l1" });
  expect(currentReceipt(rig).gaps).toEqual([gap()]);
  ack(rig);
  expect(rig.state.mailbox.answered?.seq).toBe(1n);
  expect(messages(rig)).toEqual(["m1"]);
});
