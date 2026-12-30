import { expect, test } from "bun:test";
import {
  beat,
  comes,
  copy,
  idle,
  known,
  messages,
  page,
  type Rig,
  reconnect,
  STORED,
} from "../../test/native/session-bench";

const told = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind.startsWith("mail-") ? [act.notice.kind] : []
  );

/** The host has put off message 1, message 2 is not read, and no read is answered for two minutes. */
function silent(): Rig {
  const rig = comes(comes(idle(), copy(1)), copy(2, { before: 9n }));
  rig.word("m1", "not-now");
  for (let n = 0; n < 5; n++) reconnect(rig).advance(rig.now + 30_000);
  if (rig.state.attempts.some(({ kind }) => kind === "list")) rig.answer("list", STORED);
  expect(told(rig)).toEqual(["mail-silent"]);
  return rig;
}

test("HB7: a page that only brings back what the host has put off ends no standstill while more is to be read", () => {
  const rig = silent().answer("mail", page([copy(1)], 1n, { more: true }));
  rig.word("m1", "handled");
  expect(messages(rig)).toEqual(["m1", "m1"]);
  expect(told(rig)).toEqual(["mail-silent"]);
  rig.answer("mail", page([copy(2)], 2n));
  rig.word("m2", "handled");
  expect(told(rig)).toEqual(["mail-silent", "mail-answers"]);
});

test.each([
  { what: "nothing more is to be read", brought: page([copy(1)], 2n) },
  {
    what: "it brings a message that the host was not asked about",
    brought: page([copy(1), copy(2)], 2n, { more: true }),
  },
])("HB7: such a page ends it where $what", ({ brought }) => {
  const rig = silent().answer("mail", brought);
  for (const id of messages(rig).slice(1)) rig.word(id, "handled");
  expect(told(rig)).toEqual(["mail-silent", "mail-answers"]);
});

test("HB7: a message of the mailbox before that the host has put off is no news in the present one", () => {
  const rig = comes(idle(), copy(1));
  const m2 = { mailbox_id: "m2" };
  beat(rig, { ...known(3n), ...m2 });
  rig.word("m1", "not-now");
  for (let n = 0; n < 5; n++) reconnect(rig).advance(rig.now + 30_000);
  expect(told(rig)).toEqual(["mail-silent"]);
  rig.answer("mail", page([copy(2, { message_id: "m1" })], 2n, { ...m2, more: true }));
  rig.word("m1", "handled");
  expect(told(rig)).toEqual(["mail-silent"]);
});
