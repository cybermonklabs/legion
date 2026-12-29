import { expect, test } from "bun:test";
import { heartbeatFence, openCalls } from "../native/session";
import { copy, page, Rig } from "./native-session.test";
import { ack, idle, messages } from "./native-session-cases.test";
import { known } from "./native-session-step.test";

test("LV12: a mailbox restore waits for the one in-flight read then replaces its stale page", () => {
  const rig = idle();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
  const old = rig.last("mail");
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), mailbox_id: "m2" },
    })
    .run();
  expect(rig.calls("mail")).toHaveLength(2);
  expect(openCalls(rig.state).has(old.call)).toBe(true);
  rig
    .event({
      kind: "answer",
      call: old.call,
      answer: { request_id: "old", result: page([copy(1)]) },
    })
    .run();
  expect(messages(rig)).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(3);
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
});

test("LV12: a lost answer after a reset repeats at the original five-second bound", () => {
  const rig = idle();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), mailbox_id: "m2" },
    })
    .run();
  rig.advance(4999);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.advance(5000);
  expect(rig.calls("mail")).toHaveLength(3);
  expect([...openCalls(rig.state)]).toHaveLength(1);
});

test("LV12: a page-specific wait ends with its mailbox identity", () => {
  const rig = new Rig().start().answer("mail", page([], 0n, { retry_after_ms: 20_000 }));
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), mailbox_id: "m2" },
    })
    .run();
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
});
