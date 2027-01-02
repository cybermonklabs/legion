import { expect, test } from "bun:test";
import { copy, messages, page, Rig, reconnect } from "../../test/native/session-bench";

test("rule 13: the first read of a connection counts, though the host puts off a message of the mailbox before while it is out", () => {
  const other = { mailbox_id: "other" };
  const x = copy(1, { message_id: "x" });
  const rig = new Rig().start().answer("mail", page([x]));
  rig
    .event({ kind: "live", own: true, live: { ...other, copy: copy(1, { message_id: "y" }) } })
    .run();
  rig.answer("mail", page([x], 1n, other));
  reconnect(rig);
  const { call } = rig.last("mail");
  rig.word("x", "not-now");
  rig.answer("mail", page([x, copy(2)], 2n, other));
  rig.advance(rig.now + 60_000);
  expect(rig.last("mail").call).toBe(call);
  expect(messages(rig)).toEqual(["x", "x", "m2"]);
});
