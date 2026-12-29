import { expect, test } from "bun:test";
import { copy, page, Rig, session } from "./native-session.test";
import { ack, currentReceipt, messages } from "./native-session-cases.test";

for (const answeredBeforePage of [true, false]) {
  test(`LO1: a host refusal after the mailbox moves ${answeredBeforePage ? "waits for the new page" : "uses a copy already on the new page"}`, () => {
    const rig = new Rig().start().answer("mail", page([copy(2), copy(3)]));
    rig
      .event({
        kind: "live",
        own: true,
        live: { mailbox_id: "m2", copy: copy(8, { message_id: "m2" }) },
      })
      .run();
    if (answeredBeforePage) rig.word("m2", "never");
    expect(rig.calls("refuse")).toHaveLength(0);
    rig.answer("mail", page([copy(8, { message_id: "m2" })], 8n, { mailbox_id: "m2" }));
    if (!answeredBeforePage) rig.word("m2", "never");
    expect(messages(rig)).toEqual(["m2", "m3"]);
    expect(rig.calls("refuse")).toHaveLength(1);
    expect(rig.last("refuse").request).toEqual({
      verb: "refuse",
      request: { mailbox_id: "m2", session, seq: 8n, reason: { kind: "host_refused" } },
    });
    rig.answer("refuse", { status: "refused" });
    if (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(8n);
  });
}
