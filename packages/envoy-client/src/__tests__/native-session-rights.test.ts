import { expect, test } from "bun:test";
import { rightsTo } from "../../test/native/hub-bench";
import {
  copy,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  STORED,
  saveAll,
  session,
} from "../../test/native/session-bench";
import { signedIn, signIns } from "../../test/native/session-rights-bench";
import { heartbeatFence } from "../native/session";

const MINUTE = 60_000;

test("RI1: rights invalidate old work immediately and require an empty list before mail", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.event({ kind: "rights" }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig.event({ kind: "up" }).run();
  expect(rig.last("list").request).toMatchObject({
    verb: "list",
    request: { add: [], remove: [] },
  });
  expect(rig.calls("mail")).toHaveLength(1);
  rig
    .answer("list", { status: "stored", list: { ...list, list_seq: 2n }, added: [], refused: [] })
    .answer("mail", page([copy(1), copy(2)]));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

test("RI2: rights reveal a lower hidden id without redelivering open or handled ids", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(7), copy(8)]));
  rig.word("m7", "handled").word("m8", "handled");
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  rig
    .answer("list", { status: "stored", list, added: [], refused: [] })
    .answer("mail", page([copy(5), copy(6), copy(7), copy(8)]));
  expect(messages(rig)).toEqual(["m5", "m7", "m8", "m6"]);
});

test("RI5: a live copy on the old connection is dropped while the new rights' one is dialled", () => {
  const rig = idle().event({ kind: "rights" }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  rig.advance(MINUTE);
  expect(messages(rig)).toEqual([]);
  rig.event({ kind: "up" }).run().answer("list", STORED).answer("mail", page([], 1n));
  expect(messages(rig)).toEqual([]);
});

test("RI5: a stale connection answer and live copy change nothing", () => {
  const rig = new Rig().start();
  const call = rig.last("mail");
  const version = rig.state.version;
  rig.event({ kind: "rights" }).run();
  const before = rig.state.mailbox.number.seq;
  rig.event({
    kind: "answer",
    call: call.call,
    answer: { request_id: "x", result: page([copy(1)]) },
  });
  rig
    .event({
      kind: "live",
      connection: version,
      own: true,
      live: { mailbox_id: "m1", copy: copy(1) },
    })
    .run();
  expect(rig.given()).toEqual([]);
  expect(rig.state.mailbox.number.seq).toBe(before);
});

test("RI8: buffered and put-off old-rights copies cannot return from memory", () => {
  const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig.word("m2", "not-now");
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  rig
    .answer("list", { status: "stored", list, added: [], refused: [] })
    .answer("mail", page([copy(1), copy(4)]));
  rig.word("m1", "handled").advance(5000);
  expect(messages(rig)).toEqual(["m1", "m2", "m4"]);
});

for (const isPutOff of [false, true]) {
  test(`RI8: of twenty copies the page of the new rights alone decides what follows the sixteen${isPutOff ? ", also for one put off before" : ""}`, () => {
    const all = Array.from({ length: 20 }, (_, n) => copy(n + 1));
    const rig = new Rig().start().answer("mail", page(all));
    expect(messages(rig)).toHaveLength(16);
    if (isPutOff) rig.word("m16", "not-now");
    rig.event({ kind: "rights" }).event({ kind: "up" }).run().answer("list", STORED);
    const hidden = isPutOff ? ["m16", "m18"] : ["m17", "m18"];
    rig.answer(
      "mail",
      page(
        all.filter(({ message_id }) => !hidden.includes(message_id)),
        20n
      )
    );
    const given = messages(rig).length;
    for (let seq = 1; seq <= 15; seq++) rig.word(`m${seq}`, "handled");
    rig.advance(5000);
    const after = isPutOff ? ["m17", "m19", "m20"] : ["m19", "m20"];
    expect(messages(rig).slice(16)).toEqual(after);
    expect(given).toBeLessThanOrEqual(17);
  });
}

test("FO23 v34: late project mail follows rights storage while the pending follow remains separate", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] }).run();
  rig.answer("list", {
    status: "changed",
    context_id: "other",
    list: { ...list, list_seq: 2n },
  });
  saveAll(rig);
  expect(signIns(rig)).toBe(1);
  const hidden = { ...known(1n), list_seq: 2n };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: hidden }).run();
  rig.answer("mail", page([], 1n));
  const late = rig.last("mail");
  const fresh = { context_id: "other", rights: rightsTo("ACME", "OPS") };
  rig.event({ kind: "rights", under: fresh }).event({ kind: "up", under: fresh }).run();
  signedIn(rig);
  const reads = rig.calls("mail").length;
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, add: [], remove: [] },
  });
  rig
    .event({
      kind: "answer",
      call: late.call,
      answer: { request_id: "old", result: page([copy(1)]) },
    })
    .run();
  expect(messages(rig)).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(reads);
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n } });
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      verb: "mail",
      request: expect.objectContaining({ after: new Map() }),
    })
  );
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 4n, topics: ["T"] } });
  saveAll(rig);
  expect(rig.state.follows.changes.size).toBe(0);
  expect(signIns(rig)).toBe(1);
  rig.word("m1", "handled");
  expect(rig.last("receipt").request).toEqual(
    expect.objectContaining({
      request: expect.objectContaining({
        places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
      }),
    })
  );
});
