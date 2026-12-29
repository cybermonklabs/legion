import { expect, test } from "bun:test";
import { copy, idle, known, messages, page } from "../../test/native/session-bench";
import { heartbeatFence, textOf } from "../native/session";

for (const first of ["page", "unavailable"] as const) {
  test(`RD10.${first === "page" ? "2" : "3"}: the first ${first} answer alone controls its request`, () => {
    const rig = idle();
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
    const request = rig.last("mail");
    const success = { request_id: "same", result: page([copy(1)]) };
    const refusal = {
      request_id: "same",
      refusal: { code: "unavailable", retry_after_ms: 3000 },
    } as const;
    rig
      .event({ kind: "answer", call: request.call, answer: first === "page" ? success : refusal })
      .run();
    const state = textOf(rig.state);
    const count = rig.acts.length;
    rig
      .event({ kind: "answer", call: request.call, answer: first === "page" ? refusal : success })
      .run();
    expect(textOf(rig.state)).toBe(state);
    expect(rig.acts).toHaveLength(count);
    expect(messages(rig)).toEqual(first === "page" ? ["m1"] : []);
    if (first === "unavailable") {
      rig.advance(2999);
      expect(rig.calls("mail")).toHaveLength(2);
      rig.advance(3000);
      expect(rig.last("mail").call).toBeGreaterThan(request.call);
      rig.answer("mail", page([copy(1)]));
      expect(messages(rig)).toEqual(["m1"]);
    }
  });
}
