import { expect, test } from "bun:test";
import { copy, page, Rig, session } from "./native-session.test";
import { currentReceipt } from "./native-session-cases.test";

test("RC4: a receipt answered below its sent place retries the newest place with growing pauses", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  for (const [answeredAt, nextAt] of [
    [100, 5000],
    [5100, 15_000],
    [15_100, 35_000],
  ] as const) {
    rig.advance(answeredAt);
    const count = rig.calls("receipt").length;
    rig.answer("receipt", {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
    });
    rig.advance(nextAt - 1);
    expect(rig.calls("receipt")).toHaveLength(count);
    rig.advance(nextAt);
    expect(rig.calls("receipt")).toHaveLength(count + 1);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  }
});
