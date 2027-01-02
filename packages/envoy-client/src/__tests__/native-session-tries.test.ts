import { expect, test } from "bun:test";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  saves,
  session,
} from "../../test/native/session-bench";

const later = (retry_after_ms: number) =>
  ({ refusal: { code: "unavailable", retry_after_ms } }) as const;
const told = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === "call-unfit" ? [act.notice.call] : []
  );
const refusedSeqs = (rig: Rig) =>
  rig
    .calls("refuse")
    .flatMap(({ request }) => (request.verb === "refuse" ? [request.request.seq] : []));
const follow = (rig: Rig, topic: string) =>
  rig.event({ kind: "changes", changes: [{ id: topic, topic, kind: "follow" }] }).run();
const refusals = (): Rig =>
  comes(comes(idle(), copy(1)), copy(2))
    .word("m1", "never")
    .word("m2", "never");

test("rule 11: a wait that the service names for one refusal holds no other one", () => {
  const rig = refusals();
  const [first] = rig.calls("refuse");
  if (first === undefined) throw new Error("no refusal");
  answerTo(rig, first, later(60_000)).advance(5_000);
  expect(refusedSeqs(rig)).toEqual([1n, 2n, 2n]);
  rig.answer("refuse", { status: "refused" }).advance(59_999);
  expect(refusedSeqs(rig)).toEqual([1n, 2n, 2n]);
  rig.advance(60_000);
  expect(refusedSeqs(rig)).toEqual([1n, 2n, 2n, 1n]);
});

test("rule 11: the wait that is named for the newest try counts, whatever other try or call is out", () => {
  const rig = follow(refusals(), "T");
  beat(rig, known(9n)).advance(5_000);
  const [first, second, , newest] = rig.calls("refuse");
  if (first === undefined || second === undefined || newest === undefined)
    throw new Error("no second try of the refusals");
  const count = { mail: rig.calls("mail").length, refuse: rig.calls("refuse").length };
  expect(rig.last("refuse").call).toBeGreaterThan(rig.last("mail").call);
  answerTo(rig, rig.last("mail"), later(1_000));
  answerTo(rig, rig.calls("refuse")[2] ?? first, later(1_000));
  answerTo(rig, second, later(1_000));
  rig.advance(5_999);
  expect(rig.calls("mail")).toHaveLength(count.mail);
  expect(rig.calls("refuse")).toHaveLength(count.refuse);
  rig.advance(6_000);
  expect(rig.calls("mail")).toHaveLength(count.mail + 1);
  expect(refusedSeqs(rig)).toEqual([1n, 2n, 1n, 2n, 1n]);
  rig.advance(14_999);
  expect(refusedSeqs(rig).filter((seq) => seq === 2n)).toHaveLength(2);
  rig.advance(15_000);
  expect(refusedSeqs(rig).filter((seq) => seq === 2n)).toHaveLength(3);
});

test("rule 11: a wait that is named for a read counts, also while a newer receipt is out", () => {
  const rig = beat(comes(idle(), copy(1)), known(9n))
    .advance(5_000)
    .word("m1", "handled");
  expect(rig.last("receipt").call).toBeGreaterThan(rig.last("mail").call);
  const count = rig.calls("mail").length;
  answerTo(rig, rig.last("mail"), later(1_000)).advance(5_999);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(6_000);
  expect(rig.calls("mail")).toHaveLength(count + 1);
});

test("rule 13: more of a page goes at once, also while an older try of the read is out", () => {
  const rig = new Rig().start().advance(5_000);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(1)], 1n, { more: true }));
  expect(rig.calls("mail")).toHaveLength(3);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      request: expect.objectContaining({ after: new Map([[session, 1n]]) }),
    })
  );
});

for (const [name, answer] of [
  ["no_list", { refusal: { code: "no_list" } }],
  ["bad_request", { refusal: { code: "bad_request" } }],
  ["unavailable", later(60_000)],
] as const)
  test(`rule 13: ${name} to a read from before a reset ${name === "unavailable" ? "still holds the newer one" : "says nothing of the newer one"}`, () => {
    const rig = beat(idle(), known(1n));
    const older = rig.last("mail");
    comes(rig, copy(3, { message_id: "other" }), "m2").advance(5_000);
    expect(rig.last("mail").call).toBeGreaterThan(older.call);
    const count = { list: rig.calls("list").length, mail: rig.calls("mail").length };
    answerTo(rig, older, answer);
    expect(told(rig)).toEqual([]);
    expect(rig.calls("list")).toHaveLength(count.list);
    const next = name === "unavailable" ? 65_000 : 15_000;
    rig.advance(next - 1);
    expect(rig.calls("mail")).toHaveLength(count.mail);
    rig.advance(next);
    expect(rig.calls("mail")).toHaveLength(count.mail + 1);
  });

test("section 2: a read that is told to wait keeps no finished message in memory", () => {
  const rig = ack(
    new Rig()
      .start()
      .answer("mail", page([copy(1)]))
      .word("m1", "handled")
  );
  answerTo(beat(rig, known(2n)), rig.last("mail"), later(100_000));
  ack(comes(rig, copy(2)).word("m2", "handled"));
  expect(rig.state.mailbox.identities.size).toBe(0);
});

test("rule 13: a message that comes live again while its refusal is out sends no second one at once", () => {
  const rig = comes(idle(), copy(1)).word("m1", "never");
  comes(rig, copy(2, { message_id: "m1" })).advance(4_999);
  expect(refusedSeqs(rig)).toEqual([1n]);
  rig.advance(5_000);
  expect(refusedSeqs(rig)).toEqual([1n, 2n]);
});

test("RD3: a change that is answered like the end of a list goes again after ten seconds", () => {
  const rig = follow(idle(), "T");
  const { request } = rig.last("list");
  const count = rig.calls("list").length;
  rig.answer("list", { status: "ended" }).advance(9_999);
  expect(rig.calls("list")).toHaveLength(count);
  rig.advance(10_000);
  expect(rig.calls("list")).toHaveLength(count + 1);
  expect(rig.last("list").request).toEqual(request);
});

test("rule 13: an answer to a list from before a new sign-in changes nothing, and the sign-in is still heard", () => {
  const rig = follow(idle(), "T");
  saveAll(rig);
  const older = rig.last("list");
  beat(rig, known(1n));
  comes(rig, copy(1, { log_id: "l2", list_seq: 7n })).advance(10_000);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, base: null } });
  const count = rig.calls("list").length;
  answerTo(rig, older, { result: { status: "no_list", last_write: null } });
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.calls("list")).toHaveLength(count);
  rig.answer("list", { ...STORED, list: { ...list, log_id: "l2", list_seq: 8n } });
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, base: { log_id: "l2", list_seq: 8n }, add: ["T"] },
  });
});

test("rule 13: an answer to a list sends no save again that the host still writes", () => {
  const rig = new Rig().start();
  expect(saves(rig)).toHaveLength(1);
  follow(rig, "T").answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics: ["T"] } });
  expect(saves(rig)).toHaveLength(1);
  saveAll(rig);
  const ids = saves(rig).map(({ id }) => id);
  expect(ids).toEqual([...new Set(ids)]);
});

test("section 2: a session is ready once, with the first list that is stored", () => {
  const ready = (rig: Rig) => rig.acts.filter(({ kind }) => kind === "ready").length;
  const rig = new Rig().event({ kind: "up" }).run();
  rig.answer("list", { status: "changed", context_id: "c", list });
  saveAll(rig);
  expect(ready(rig)).toBe(0);
  rig.answer("list", STORED);
  expect(ready(rig)).toBe(1);
  reconnect(rig.event({ kind: "rights" })).answer("list", STORED);
  expect(ready(rig)).toBe(1);
});
