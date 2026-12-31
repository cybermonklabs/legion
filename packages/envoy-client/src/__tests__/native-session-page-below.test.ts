import { describe, expect, test } from "bun:test";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  gap,
  idle,
  known,
  messages,
  page,
  type Rig,
  reconnect,
  saveAll,
  session,
} from "../../test/native/session-bench";

const lines = (rig: Rig) => rig.acts.filter(({ kind }) => kind === "line");
const lineOf = (messageId: string, since: number) => ({
  kind: "line" as const,
  what: "copy-below-read",
  messageId,
  since,
});

/** @internal The host has handled 1 to 3 and the service has confirmed them, so their ids are forgotten. The read names 3. */
function readsAfterThree(): Rig {
  const rig = idle();
  saveAll(rig);
  for (const seq of [1, 2, 3]) comes(rig, copy(seq)).word(`m${seq}`, "handled");
  while (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
  expect(rig.state.mailbox.identities.size).toBe(0);
  beat(rig, known(5n));
  expect(rig.last("mail").request).toMatchObject({ request: { after: new Map([[session, 3n]]) } });
  return rig;
}

describe("rule 3: a page gives nothing at or below the number that its read named", () => {
  for (const seq of [2, 3])
    for (const more of [false, true])
      test(`copy ${seq} beside 4 after a read from 3${more ? ", with more to come" : ""}`, () => {
        const rig = readsAfterThree();
        const before = messages(rig).length;
        rig.answer("mail", page([copy(seq), copy(4)], more ? 4n : 5n, { more }));
        expect(messages(rig).slice(before)).toEqual(["m4"]);
        expect(lines(rig)).toEqual([lineOf(`m${seq}`, rig.now)]);
        rig.word("m4", "handled");
        expect(currentReceipt(rig).places.get(session)?.seq).toBe(more ? 4n : 5n);
      });

  test("nor one that the library has never heard of, and it holds no place", () => {
    const rig = readsAfterThree();
    const before = messages(rig).length;
    rig.answer("mail", page([copy(2, { message_id: "new" })], 5n));
    expect(messages(rig)).toHaveLength(before);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(5n);
    expect(lines(rig)).toEqual([lineOf("new", rig.now)]);
  });

  test("the gaps of such a page count as before", () => {
    const rig = readsAfterThree();
    rig.answer("mail", page([copy(2)], 5n, { gaps: [gap()] }));
    expect(rig.acts.some((act) => act.kind === "give" && act.item.kind === "gap")).toBe(true);
  });

  test("a read that names no number gives a copy with a low number", () => {
    const rig = reconnect(readsAfterThree());
    const before = messages(rig).length;
    rig.answer("mail", page([copy(2, { message_id: "hidden before" })], 5n));
    expect(messages(rig).slice(before)).toEqual(["hidden before"]);
    expect(lines(rig)).toEqual([]);
  });

  test("a number counts only under the mailbox that the read named it for", () => {
    const rig = readsAfterThree();
    const before = messages(rig).length;
    const low = page([copy(2, { message_id: "other" })], 2n, { mailbox_id: "m2" });
    answerTo(rig, rig.last("mail"), { refusal: { code: "other_mailbox", mailbox_id: "m2" } });
    rig.advance(rig.now + 10_000).answer("mail", low);
    expect(messages(rig).slice(before)).toEqual(["other"]);
    expect(lines(rig)).toEqual([]);
  });
});
