import { describe, expect, test } from "bun:test";
import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import {
  ack,
  answerTo,
  comes,
  copy,
  currentReceipt,
  idle,
  page,
  type Rig,
  reconnect,
  saveAll,
  session,
} from "../../test/native/session-bench";

type Numbered = readonly [seq: number, id: string];

const numbered = ([seq, message_id]: Numbered): SessionMailCopy => ({ ...copy(seq), message_id });
const shown = (through: number, copies: readonly Numbered[], mailbox_id = "m1", more = false) =>
  page(copies.map(numbered), BigInt(through), { mailbox_id, more });

const refused = (rig: Rig) =>
  rig.calls("refuse").map(({ request }) => {
    if (request.verb !== "refuse") throw new Error("no refusal");
    return `${request.request.mailbox_id}#${request.request.seq}`;
  });
const goesTo = (rig: Rig, mailbox_id: string) =>
  answerTo(reconnect(rig), rig.last("mail"), { refusal: { code: "other_mailbox", mailbox_id } });

function opened(): Rig {
  const rig = idle();
  saveAll(rig);
  comes(rig, numbered([1, "W"])).word("W", "handled");
  return comes(rig, numbered([2, "X"]));
}

describe("rule 8: a refusal goes only under the number at which the present reading last showed its message", () => {
  test("the page after a connection shows the message higher, and another one under its old number", () => {
    const rig = reconnect(opened()).answer(
      "mail",
      shown(3, [
        [2, "Y"],
        [3, "X"],
      ])
    );
    expect(refused(rig.word("X", "never"))).toEqual(["m1#3"]);
  });

  test("the same where a late copy has shown the message once more under a lower number", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, numbered([1, "X"]));
    reconnect(rig).answer(
      "mail",
      shown(2, [
        [1, "Y"],
        [2, "X"],
      ])
    );
    expect(refused(rig.word("X", "never"))).toEqual(["m1#2"]);
  });

  test("the page after a connection shows the message lower, and its old number is gone over", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, numbered([1, "W"])).word("W", "handled");
    comes(rig, numbered([2, "V"])).word("V", "handled");
    comes(rig, numbered([3, "X"]));
    reconnect(rig).answer(
      "mail",
      shown(4, [
        [2, "X"],
        [4, "Y"],
      ])
    );
    expect(refused(rig.word("X", "never"))).toEqual(["m1#2"]);
  });

  test("a refusal that was out goes again under the new number", () => {
    const rig = opened().word("X", "never");
    expect(refused(rig)).toEqual(["m1#2"]);
    reconnect(rig).answer(
      "mail",
      shown(3, [
        [2, "Y"],
        [3, "X"],
      ])
    );
    expect(refused(rig)).toEqual(["m1#2", "m1#3"]);
  });

  for (const isFirst of [true, false])
    test(`none goes where the page shows only another message at that number, never ${isFirst ? "before" : "after"} it`, () => {
      const rig = opened();
      if (isFirst) rig.word("X", "never");
      const before = refused(rig).length;
      reconnect(rig).answer("mail", shown(2, [[2, "Y"]]));
      if (!isFirst) rig.word("X", "never");
      rig.word("Y", "handled");
      for (let half = 0; half < 10; half += 1) {
        const isOut = (what: string) => rig.state.attempts.some(({ kind }) => kind === what);
        if (isOut("mail")) rig.answer("mail", shown(2, [[2, "Y"]]));
        if (isOut("receipt")) ack(rig);
        rig.advance(rig.now + 30_000);
      }
      expect(refused(rig)).toHaveLength(before);
      const told = rig.acts.filter(
        (act) => act.kind === "tell" && act.notice.kind === "mail-silent"
      );
      expect([...told, ...rig.acts.filter(({ kind }) => kind === "line")]).toEqual([]);
    });

  test("a message that the page only hides stays in the reading at its number", () => {
    const rig = reconnect(opened()).answer("mail", shown(3, [[3, "Y"]]));
    expect(refused(rig.word("X", "never").word("Y", "handled"))).toEqual(["m1#2"]);
    rig.answer("refuse", { status: "not_here" });
    ack(rig).advance(rig.now + 1_000);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
  });

  test("a message that a page shows again at the number of a copy out of line holds the place until its refusal is answered", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, numbered([1, "W"])).word("W", "handled");
    ack(rig);
    comes(rig, numbered([2, "X"])).word("X", "never");
    comes(rig, { ...numbered([2, "X"]), before: 0n });
    const shows = shown(3, [
      [2, "X"],
      [3, "Y"],
    ]);
    reconnect(rig).answer("mail", shows).word("Y", "handled");
    const places = () =>
      rig
        .calls("receipt")
        .map(({ request }) =>
          request.verb === "receipt" ? request.request.places.get(session)?.seq : undefined
        );
    expect(places().filter((seq) => seq !== undefined && seq > 1n)).toEqual([]);
    rig.answer("refuse", { status: "refused" });
    while (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
    rig.advance(rig.now + 1_000);
    expect(places().at(-1)).toBe(3n);
  });

  for (const isBefore of [true, false])
    test(`a late number that a page has since given to another message holds no place, never ${isBefore ? "before" : "after"} the page`, () => {
      const rig = idle();
      saveAll(rig);
      comes(rig, { ...numbered([2, "X"]), before: 0n });
      comes(rig, numbered([1, "X"]));
      if (isBefore) rig.word("X", "never");
      const before = refused(rig).length;
      const shows = shown(1, [[1, "Y"]]);
      reconnect(rig).answer("mail", shows);
      if (!isBefore) rig.word("X", "never");
      rig.word("Y", "handled");
      if (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
      rig.advance(rig.now + 1_000);
      expect(refused(rig)).toHaveLength(before);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    });

  for (const isBefore of [true, false])
    test(`a number that a page gave to another message in a mailbox that came back holds no place, never ${isBefore ? "before" : "after"} the page`, () => {
      const rig = opened();
      goesTo(rig, "m3").answer("mail", shown(5, [[5, "X"]], "m3"));
      if (isBefore) rig.word("X", "never");
      const before = refused(rig).length;
      const shows = shown(2, [[2, "Y"]]);
      goesTo(rig, "m1").answer("mail", shows);
      if (!isBefore) rig.word("X", "never");
      rig.word("Y", "handled");
      for (const until = rig.now + 3_600_000; rig.now < until; rig.advance(rig.now + 30_000)) {
        const isOut = (what: string) => rig.state.attempts.some(({ kind }) => kind === what);
        if (isOut("mail")) rig.answer("mail", shows);
        if (isOut("receipt")) ack(rig);
      }
      expect(refused(rig)).toHaveLength(before);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
      expect(rig.acts.filter(({ kind }) => kind === "line" || kind === "tell")).toEqual([]);
    });

  test("while the pages have not reached the message in another mailbox, nothing goes", () => {
    const rig = goesTo(opened(), "m3").answer("mail", shown(1, [[1, "Y"]], "m3", true));
    rig.word("X", "never").advance(rig.now + 20_000);
    expect(refused(rig)).toEqual([]);
    rig.answer("mail", shown(2, [[2, "X"]], "m3"));
    expect(refused(rig)).toEqual(["m3#2"]);
  });

  test("nor under the old number of a mailbox that is the present one again", () => {
    const rig = goesTo(opened(), "m3").answer("mail", shown(5, [[5, "X"]], "m3"));
    goesTo(rig, "m1").answer("mail", shown(1, [[1, "Y"]], "m1", true));
    rig.word("X", "never").advance(rig.now + 20_000);
    expect(refused(rig)).toEqual([]);
    rig.answer(
      "mail",
      shown(3, [
        [2, "Z"],
        [3, "X"],
      ])
    );
    expect(refused(rig)).toEqual(["m1#3"]);
  });

  test("never before the first page of a connection goes once that page shows the message", () => {
    const rig = reconnect(opened()).word("X", "never");
    expect(refused(rig)).toEqual([]);
    rig.answer("mail", shown(2, [[2, "X"]]));
    expect(refused(rig)).toEqual(["m1#2"]);
  });

  test("a session that ends does not wait for a refusal without a number", () => {
    const rig = reconnect(opened()).answer("mail", shown(2, [[2, "Y"]]));
    rig.word("X", "never").word("Y", "handled");
    ack(rig).event({ kind: "close", withinMs: 20_000 }).run();
    ack(rig);
    expect(rig.acts.at(-1)).toMatchObject({ kind: "end-presence" });
  });
});
