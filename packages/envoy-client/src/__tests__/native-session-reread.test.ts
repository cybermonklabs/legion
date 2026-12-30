import { expect, test } from "bun:test";
import {
  copy,
  currentReceipt,
  gap,
  messages,
  moves,
  page,
  Rig,
  reconnect,
  session,
} from "../../test/native/session-bench";

const range = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, at) => copy(from + at));
const ids = (from: number, to: number) => range(from, to).map(({ message_id }) => message_id);

test("RD7: the page behind sixteen old calls is dropped with the ones put off, and all come back in order", () => {
  const rig = new Rig().start().answer("mail", page(range(1, 16)));
  reconnect(rig).answer("mail", page(range(1, 20)));
  for (const id of ids(5, 16)) rig.word(id, "not-now");
  expect(messages(rig)).toEqual(ids(1, 16));
  rig.advance(4999);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.advance(5000);
  expect(rig.calls("mail")).toHaveLength(3);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      request: expect.objectContaining({ after: new Map() }),
    })
  );
  expect(messages(rig)).toEqual(ids(1, 16));
  rig.answer("mail", page(range(1, 20)));
  for (const id of ids(5, 8)) rig.word(id, "handled");
  expect(messages(rig).slice(16)).toEqual(ids(5, 20));
});
test("RD5: an old put-off resets reading and holds the receipt below the dropped run", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  rig.word("m1", "handled");
  for (let seq = 2; seq <= 5; seq++) rig.word(`m${seq}`, "not-now");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(6) } }).run();
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  expect(messages(rig)).toHaveLength(5);
  rig.advance(5000);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      verb: "mail",
      request: expect.objectContaining({ after: new Map() }),
    })
  );
  rig.answer("mail", page([copy(2), copy(3), copy(4), copy(5), copy(6)]));
  expect(messages(rig).slice(5)).toEqual(["m2", "m3", "m4", "m5", "m6"]);
});

test("RD5: gone copies beyond one page do not block the next page of their reread", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m3", "not-now").word("m2", "not-now").word("m1", "not-now");
  rig.advance(5000).answer("mail", page([], 1n, { more: true }));
  expect(rig.calls("mail")).toHaveLength(4);
  rig.answer("mail", page([copy(2), copy(3)]));
  expect(messages(rig).slice(3)).toEqual(["m2", "m3"]);
});

test("RD5: an old host put-off drops the new first page that is out, and returns by the page of a new read", () => {
  const five = [copy(1), copy(2), copy(3), copy(4), copy(5)];
  const rig = new Rig().start().answer("mail", page(five));
  reconnect(rig).word("m2", "not-now");
  const count = rig.calls("mail").length;
  rig.advance(4_999).answer("mail", page([...five, copy(6)], 6n));
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(5_000);
  expect(messages(rig)).toHaveLength(5);
  expect(rig.calls("mail")).toHaveLength(count + 1);
  rig.word("m5", "not-now").word("m4", "not-now").word("m3", "not-now");
  rig.answer("mail", page([...five, copy(6)], 6n)).advance(10_000);
  expect(rig.calls("mail")).toHaveLength(count + 2);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      request: expect.objectContaining({ after: new Map() }),
    })
  );
  rig.answer("mail", page([...five, copy(6)], 6n));
  expect(messages(rig).slice(5)).toEqual(["m2", "m3", "m4", "m5", "m6"]);
});

test("RD6: a hidden server-unreadable copy returns by its id after reconnect", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(9)], 9n, { gaps: [gap()] }));
  reconnect(rig).answer("mail", page([copy(5), copy(7), copy(9)], 9n));
  expect(messages(rig)).toEqual(["m5", "m9", "m7"]);
});

test("RD7: a first read runs with a full row and a dropped page cannot block rereading", () => {
  const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2)]));
  reconnect(rig);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig.word("m1", "not-now").word("m2", "not-now");
  rig.advance(5000);
  expect(rig.calls("mail")).toHaveLength(3);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      verb: "mail",
      request: expect.objectContaining({ after: new Map() }),
    })
  );
  rig.answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  expect(messages(rig).slice(2)).toEqual(["m1", "m2"]);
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

test("RD7: what the host has put off under the mailbox before comes after an older message that only the new mailbox brings", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1), copy(4)]))
    .word("m4", "not-now");
  moves(rig, page([copy(1), copy(3), copy(4)], 4n, { mailbox_id: "m2" }));
  rig.word("m1", "handled").advance(5_000);
  expect(messages(rig).slice(2)).toEqual(["m3", "m4"]);
});
