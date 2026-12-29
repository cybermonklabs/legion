import { expect, test } from "bun:test";
import { heartbeatFence } from "../native/session";
import { copy, page, Rig, session } from "./native-session.test";
import { ack, currentReceipt, gap, idle, messages, reconnect } from "./native-session-cases.test";
import { known } from "./native-session-step.test";

test("RD2: page wait drops live mail and delays the next read for three seconds", () => {
  const rig = idle()
    .event({ kind: "heartbeat", fence: heartbeatFence(idle().state), mail: known(2n) })
    .run();
  rig.answer("mail", page([], 0n, { retry_after_ms: 3000 }));
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  expect(messages(rig)).toEqual([]);
  const count = rig.calls("mail").length;
  rig.advance(2999);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(3000).answer("mail", page([copy(1), copy(2)]));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

for (const fault of ["more", "missing-through"] as const) {
  test(`RD3: ${fault} unreadable pages pause and report mail silence after two minutes`, () => {
    const rig = new Rig().start();
    const broken =
      fault === "more" ? page([], 0n, { more: true }) : page([], 0n, { through: new Map() });
    for (const now of [0, 5000, 15_000, 35_000, 65_000, 95_000, 125_000])
      rig.advance(now).answer("mail", broken);
    expect(rig.given()).toEqual([]);
    expect(rig.calls("mail")).toHaveLength(7);
    expect(
      rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
    ).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
  });
}

test("RD5: an old host put-off before the new first page waits then returns by that page", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  reconnect(rig).word("m2", "not-now");
  const count = rig.calls("mail").length;
  rig.advance(4999);
  expect(messages(rig)).toHaveLength(5);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  rig.word("m5", "not-now").word("m4", "not-now").word("m3", "not-now");
  rig.advance(9999);
  expect(rig.last("mail").request).toMatchObject({ request: { after: new Map() } });
});

test("RD6: a hidden server-unreadable copy returns by its id after reconnect", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(9)], 9n, { gaps: [gap()] }));
  reconnect(rig).answer("mail", page([copy(5), copy(7), copy(9)], 9n));
  expect(messages(rig)).toEqual(["m5", "m9", "m7"]);
});

test("RD7: sixteen open host calls do not delay the reconnect's first page for ten minutes", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 16 }, (_, n) => copy(n + 1))));
  reconnect(rig);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(17), copy(18), copy(19), copy(20)]));
  rig.advance(600_000);
  expect(messages(rig)).toHaveLength(16);
  rig.word("m1", "handled");
  expect(messages(rig).at(-1)).toBe("m17");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});

test("RD7: an old and a current copy put off together both return from the place in stored order", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2)]));
  rig.word("m2", "not-now").word("m1", "not-now");
  rig.advance(5000);
  expect(messages(rig)).toEqual(["m1", "m2"]);
  rig.answer("mail", page([copy(1), copy(2)]));
  expect(messages(rig).slice(2)).toEqual(["m1", "m2"]);
});

test("RD9: a gap beside seventy-three-hour open calls does not cancel them", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6), copy(7)]));
  rig
    .advance(73 * 3_600_000)
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(7n), gaps: true },
    })
    .run();
  rig.answer("mail", page([], 7n, { gaps: [gap()] }));
  expect(rig.given().filter((act) => act.kind === "give" && act.item.kind === "gap")).toHaveLength(
    1
  );
  rig.word("m5", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(5n);
});

test("RD11: a late numbered page cannot undo a receipted live advance", () => {
  const rig = new Rig().start().answer("mail", page([], 10n));
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(10n), gaps: true },
    })
    .run();
  const read = rig.last("mail");
  rig
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(11) } })
    .run()
    .word("m11", "handled");
  ack(rig);
  rig
    .event({
      kind: "answer",
      call: read.call,
      answer: { request_id: "old", result: page([], 10n) },
    })
    .run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(12) } }).run();
  expect(messages(rig)).toEqual(["m11", "m12"]);
  expect(rig.calls("mail")).toHaveLength(2);
});
