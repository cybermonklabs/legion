import { expect, test } from "bun:test";
import { copy, page, Rig } from "./native-session.test";
import { gap, messages } from "./native-session-cases.test";

test("GP2: a restored page's gap precedes new mail without constraining a revived put-off copy", () => {
  const rig = new Rig().start().answer("mail", page([copy(2), copy(3)]));
  rig.word("m2", "not-now");
  rig.word("m3", "handled");
  const receipt = rig.last("receipt");
  rig
    .event({
      kind: "answer",
      call: receipt.call,
      answer: { request_id: "old", refusal: { code: "other_mailbox", mailbox_id: "m2" } },
    })
    .run();
  const before = rig.given().length;
  rig.answer(
    "mail",
    page([copy(2), copy(4)], 4n, { mailbox_id: "m2", gaps: [{ ...gap(), mailbox_id: "m2" }] })
  );
  rig.advance(5000);
  const given = rig.given().slice(before);
  const gapAt = given.findIndex((act) => act.item.kind === "gap");
  const newAt = given.findIndex(
    (act) => act.item.kind === "message" && act.item.mail.message_id === "m4"
  );
  expect(gapAt).toBeGreaterThanOrEqual(0);
  expect(newAt).toBeGreaterThan(gapAt);
  expect(messages(rig).filter((id) => id === "m2")).toHaveLength(2);
});
