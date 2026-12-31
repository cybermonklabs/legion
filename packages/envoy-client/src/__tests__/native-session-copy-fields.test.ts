import { expect, test } from "bun:test";
import { decodeSessionMailAnswer } from "@legion/contracts/envoy-native";
import { copy, currentReceipt, messages, Rig, session } from "../../test/native/session-bench";

test("NF1.3: a wrong-type field refuses one wire copy while an unknown field preserves its neighbour", () => {
  const ids = ["1", "2", "3", "4"].map((digit) => digit.repeat(64));
  const copies = ids.map((message_id, at) => ({
    ...copy(at + 1, { message_id }),
    first_at: 1,
    handled_elsewhere: "no",
    mention_dedupe_keys: {},
  }));
  const answer = decodeSessionMailAnswer(
    JSON.stringify(
      {
        request_id: "a".repeat(32),
        result: {
          mailbox_id: "m1",
          log_id: "l1",
          through: { [session]: { seq: 4, log_seq: 40 } },
          copies: [
            copies[0],
            { ...copies[1], publisher: 12 },
            { ...copies[2], future: { word: true } },
            copies[3],
          ],
          gaps: [],
          given_again: [],
          more: false,
        },
      },
      (_key, value) => (typeof value === "bigint" ? Number(value) : value)
    )
  );
  if (!("result" in answer)) throw new Error("no page");
  const rig = new Rig().start().answer("mail", answer.result);
  expect(messages(rig)).toEqual([ids[0], ids[2], ids[3]]);
  const word = rig.given().find(({ item }) => item.kind === "unreadable");
  if (word === undefined) throw new Error("no bad-copy word");
  expect(word.item).toMatchObject({
    kind: "unreadable",
    messageId: ids[1],
    reason: { kind: "unreadable" },
  });
  expect(rig.calls("refuse")).toHaveLength(0);
  rig.event({ kind: "word", call: word.call, word: "handled" }).run();
  expect(rig.last("refuse").request).toMatchObject({
    request: { seq: 2n, reason: { kind: "unreadable" } },
  });
  rig.word(ids[0] ?? "", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});
