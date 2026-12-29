import { expect, test } from "bun:test";
import { heartbeatFence } from "../native/session";
import { copy, page, Rig } from "./native-session.test";
import {
  ack,
  currentReceipt,
  gap,
  giveGap,
  idle,
  messages,
  reconnect,
} from "./native-session-cases.test";
import { known } from "./native-session-step.test";

test("GP1: an unseen store loss does not delay a valid live copy before its gap heartbeat", () => {
  const rig = idle();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(1n), gaps: true },
    })
    .run();
  rig.answer("mail", page([], 1n, { gaps: [gap()] }));
  expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
    "message",
    "gap",
  ]);
});

test("GP2: a gap waits for a free one of sixteen slots, before new page copies", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 16 }, (_, n) => copy(n + 1))));
  reconnect(rig).answer("mail", page([copy(17), copy(18), copy(19)], 19n, { gaps: [gap()] }));
  expect(rig.given()).toHaveLength(16);
  rig.word("m1", "handled");
  expect(rig.given().at(-1)).toMatchObject({ item: { kind: "gap" } });
  giveGap(rig, "not-now");
  rig.advance(5000);
  expect(rig.given().at(-1)).toMatchObject({ item: { kind: "gap" } });
  giveGap(rig, "never");
  rig.advance(10_000);
  expect(rig.given().at(-1)).toMatchObject({ item: { kind: "gap" } });
  expect(messages(rig)).not.toContain("m17");
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([]);
  ack(rig);
  expect(currentReceipt(rig).gaps).toEqual([gap()]);
});

test("GP4: an unsaved gap alone is delivered after a new program starts", () => {
  const first = new Rig().start().answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(first.state.mailbox.savedGaps).toEqual([]);
  const second = new Rig().start().answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(second.given()[0]).toMatchObject({ item: { kind: "gap", gap: gap() } });
  giveGap(second, "handled");
  ack(second);
  ack(second);
  reconnect(second).answer("mail", page([], 0n));
  expect(
    second.given().filter((act) => act.kind === "give" && act.item.kind === "gap")
  ).toHaveLength(1);
});

for (const broken of [false, true]) {
  test(`GP5: a joined gap remains new ${broken ? "across a break" : "on the same connection"} after the original is saved`, () => {
    const old = gap(10);
    const joined = { ...gap(9), last_lost: 20n };
    const rig = new Rig().start().answer("mail", page([], 0n, { gaps: [old] }));
    ack(rig);
    giveGap(rig, "handled");
    if (broken) reconnect(rig).answer("mail", page([], 20n, { gaps: [joined] }));
    else {
      ack(rig);
      rig
        .event({
          kind: "heartbeat",
          fence: heartbeatFence(rig.state),
          mail: { ...known(20n), gaps: true },
        })
        .run();
      rig.answer("mail", page([], 20n, { gaps: [joined] }));
    }
    expect(
      rig
        .given()
        .flatMap((act) =>
          act.kind === "give" && act.item.kind === "gap" ? [act.item.gap.since] : []
        )
    ).toEqual([10, 9]);
    giveGap(rig, "handled");
    if (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
    const receipt = currentReceipt(rig);
    expect(receipt.gaps).toContainEqual(joined);
    expect(receipt.gaps.some((value) => value.since === 10)).toBe(false);
  });
}
