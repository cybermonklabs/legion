import { describe, expect, test } from "bun:test";
import {
  ack,
  copy,
  currentReceipt,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
  withOptions,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

test("LO1: an unanswered refusal follows its id to the restored number, not the reused old number", () => {
  const rig = new Rig().start().answer("mail", page([copy(5)]));
  rig.word("m5", "never");
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), mailbox_id: "m2", newest: new Map([[session, 8n]]) },
    })
    .run();
  const before = rig.calls("refuse").length;
  rig.answer(
    "mail",
    page([copy(5, { message_id: "other" }), copy(8, { message_id: "m5" })], 8n, {
      mailbox_id: "m2",
    })
  );
  expect(messages(rig)).toEqual(["m5", "other"]);
  expect(rig.calls("refuse")).toHaveLength(before + 1);
  expect(rig.last("refuse").request).toMatchObject({
    verb: "refuse",
    request: { mailbox_id: "m2", seq: 8n, reason: { kind: "host_refused" } },
  });
});

for (const answeredBeforePage of [true, false]) {
  test(`LO1: a host refusal after the mailbox moves ${answeredBeforePage ? "waits for the new page" : "uses a copy already on the new page"}`, () => {
    const rig = new Rig().start().answer("mail", page([copy(2), copy(3)]));
    rig
      .event({
        kind: "live",
        own: true,
        live: { mailbox_id: "m2", copy: copy(8, { message_id: "m2" }) },
      })
      .run();
    if (answeredBeforePage) rig.word("m2", "never");
    expect(rig.calls("refuse")).toHaveLength(0);
    rig.answer("mail", page([copy(8, { message_id: "m2" })], 8n, { mailbox_id: "m2" }));
    if (!answeredBeforePage) rig.word("m2", "never");
    expect(messages(rig)).toEqual(["m2", "m3"]);
    expect(rig.calls("refuse")).toHaveLength(1);
    expect(rig.last("refuse").request).toEqual({
      verb: "refuse",
      request: { mailbox_id: "m2", session, seq: 8n, reason: { kind: "host_refused" } },
    });
    rig.answer("refuse", { status: "refused" });
    if (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(8n);
  });
}

test("LO1: five open and two handled copies take restored numbers without duplicate host calls", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 7 }, (_, n) => copy(n + 1))));
  rig.word("m6", "handled").word("m7", "handled");
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), mailbox_id: "m2" },
    })
    .run();
  rig.answer(
    "mail",
    page(
      Array.from({ length: 7 }, (_, n) => copy(11 + n, { message_id: `m${n + 1}` })),
      17n,
      { mailbox_id: "m2" }
    )
  );
  expect(messages(rig)).toHaveLength(7);
  for (let n = 1; n <= 5; n++) rig.word(`m${n}`, "handled");
  ack(rig);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(17n);
});

for (const noList of [false, true]) {
  test(`LO2: restored log ${noList ? "without a service list asks for a whole list" : "adopts the service list and sends only its unanswered change"}`, () => {
    const rig = withOptions({
      isNew: false,
      changes: [{ id: "u", topic: "U", kind: "follow" }],
      savedList: { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["T"] },
    })
      .start()
      .answer("mail", page());
    rig
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: { ...known(), log_id: "l2", list_seq: noList ? null : 3n },
      })
      .run();
    rig.advance(10_000);
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, base: null, whole: false, add: [] },
    });
    if (noList) {
      rig.answer("list", { status: "no_list", last_write: null });
      saveAll(rig);
      expect(rig.acts.filter((act) => act.kind === "whole")).toHaveLength(1);
      rig.event({ kind: "whole", words: [{ id: "all", topic: "U", kind: "follow" }] }).run();
      expect(rig.last("list").request).toMatchObject({
        request: { start: true, whole: true, add: ["U"] },
      });
    } else {
      rig.answer("list", {
        status: "changed",
        context_id: "c",
        list: { ...list, log_id: "l2", list_seq: 3n, topics: [] },
      });
      rig.answer("list", {
        status: "stored",
        list: { ...list, log_id: "l2", list_seq: 4n, topics: [] },
        added: [],
        refused: [],
      });
      expect(rig.last("list").request).toMatchObject({
        request: { start: false, add: ["U"], whole: false },
      });
    }
  });
}

test("LO3: foreign-log live copy causes a null-base sign-in before one read", () => {
  const rig = idle();
  rig
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1, { log_id: "l2" }) } })
    .run();
  expect(messages(rig)).toEqual([]);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, base: null, whole: false },
  });
  expect(rig.calls("mail")).toHaveLength(1);
  rig.answer("list", {
    status: "stored",
    list: { ...list, log_id: "l2", list_seq: 1n },
    added: [],
    refused: [],
  });
  expect(rig.calls("mail")).toHaveLength(2);
});

test("rule 13: a live copy of another log leaves the reading, so a copy that was put off comes once, and before it", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  rig.word("m2", "not-now");
  const live = { mailbox_id: "m1", copy: copy(3, { log_id: "l2" }) };
  rig.event({ kind: "live", own: true, live }).run();
  rig.answer("list", { ...STORED, list: { ...list, log_id: "l2", list_seq: 2n } });
  rig.advance(5_000);
  expect(messages(rig)).toEqual(["m1", "m2", "m2"]);
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      request: expect.objectContaining({ after: new Map([[session, 2n]]), reach: 3n }),
    })
  );
});

test("LO7: a lower first list in a restored log admits otherwise-next live mail", () => {
  const rig = idle();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), log_id: "l2", list_seq: 3n },
    })
    .run();
  rig.answer("list", {
    status: "stored",
    list: { ...list, log_id: "l2", list_seq: 3n },
    added: [],
    refused: [],
  });
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(1, { log_id: "l2", list_seq: 3n }) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1"]);
});

test("LO8: a receipt keeps an old-log place beside a newer-log handled id", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6), copy(7, { log_id: "l2" })]));
  rig.word("m7", "handled");
  ack(rig);
  rig.word("m5", "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 5n, log_seq: 50n, log_id: "l1" });
  expect(rig.state.handledAnswered).toMatchObject({ message_id: "m7", log_id: "l2" });
});

test("LO8: a live copy of the new log is receipted beside the old log's own place", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6)]));
  const l2 = { ...list, log_id: "l2", list_seq: 3n };
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(7, { log_id: "l2", log_seq: 3n, list_seq: 3n }) },
    })
    .run();
  rig.answer("list", { ...STORED, list: l2 });
  const seven = copy(7, { log_id: "l2", log_seq: 3n, list_seq: 3n });
  rig.answer(
    "mail",
    page([copy(5), copy(6), seven], 7n, {
      log_id: "l2",
      through: new Map([[session, { seq: 7n, log_seq: 3n, log_id: "l2" }]]),
    })
  );
  expect(messages(rig)).toEqual(["m5", "m6", "m7"]);
  rig.word("m5", "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 5n, log_seq: 50n, log_id: "l1" });
  ack(rig);
  rig.word("m7", "handled");
  expect(currentReceipt(rig).handled).toMatchObject({
    message_id: "m7",
    log_seq: 3n,
    log_id: "l2",
  });
  ack(rig);
  rig.word("m6", "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 7n, log_seq: 3n, log_id: "l2" });
});

test("LO9: replaces_wanted signs in once without a host change or predecessor name", () => {
  const rig = idle();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), replaces_wanted: true },
    })
    .run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", { status: "stored", list, added: [], refused: [] });
  const count = rig.calls("list").length;
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known() }).run();
  expect(rig.calls("list")).toHaveLength(count);
});

for (const heartbeat of [false, true]) {
  test(`LO10: ${heartbeat ? "heartbeat begun before a list answer cannot lower the accepted list" : "late older list answer changes neither the lower base nor the first threshold"}`, () => {
    const rig = idle();
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
    const old = rig.last("list");
    const fence = heartbeatFence(rig.state, rig.now);
    if (!heartbeat) expect(rig.advance(10_000).last("list").call).toBeGreaterThan(old.call);
    rig.answer("list", {
      status: "stored",
      list: { ...list, list_seq: heartbeat ? 9n : 0n },
      added: [],
      refused: [],
    });
    if (heartbeat)
      rig.event({ kind: "heartbeat", fence, mail: { ...known(), list_seq: 0n } }).run();
    else
      rig
        .event({
          kind: "answer",
          call: old.call,
          answer: {
            request_id: "old",
            result: { status: "stored", list: { ...list, list_seq: 9n }, added: [], refused: [] },
          },
        })
        .run();
    expect(rig.state.follows.base?.list_seq).toBe(heartbeat ? 9n : 0n);
    expect(rig.state.follows.firstList?.list_seq).toBe(1n);
  });
}

test("LO1: a receipt answered other_mailbox leaves the next one free to go after the new page", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  const receipt = rig.last("receipt");
  const answer = { request_id: "old", refusal: { code: "other_mailbox", mailbox_id: "m2" } };
  rig.event({ kind: "answer", call: receipt.call, answer }).run();
  rig.answer("mail", page([copy(8, { message_id: "m1" })], 8n, { mailbox_id: "m2" }));
  expect(rig.calls("receipt")).toHaveLength(2);
  expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m2", handled: { message_id: "m1" } });
});

test("LO1: a late receipt answer of the old mailbox settles nothing in the new one", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  const receipt = rig.last("receipt");
  const { places } = currentReceipt(rig);
  const mail = { ...known(), mailbox_id: "m2" };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  const answer = { request_id: "old", result: { mailbox_id: "m1", log_id: "l1", places } };
  rig.event({ kind: "answer", call: receipt.call, answer }).run();
  rig.answer("mail", page([copy(8, { message_id: "m1" })], 8n, { mailbox_id: "m2" }));
  expect(rig.calls("receipt")).toHaveLength(2);
  expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m2", handled: { message_id: "m1" } });
});

test("FO27 v34: changed rights preserve a nonempty whole recovery through its retry", () => {
  const rig = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["T", "U"] },
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: { ...list, topics: ["T", "U"] } })
    .answer("mail", page());
  saveAll(rig);
  const mail = { ...known(), list_seq: 2n };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  const before = rig.last("list").request;
  expect(before).toMatchObject({
    request: { start: true, whole: true, base: { log_id: "l1", list_seq: 1n }, add: ["T", "U"] },
  });
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  expect(rig.last("list").request).toEqual(before);
  const lists = rig.calls("list").length;
  rig.advance(10_000);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toEqual(before);
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
});

describe("rule 13: the pause of a put-off copy holds no first read of another mailbox", () => {
  const moved = (rig: Rig, mailbox_id = "m2"): Rig =>
    rig
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: { ...known(), mailbox_id },
      })
      .run();
  const reads = (rig: Rig) => rig.calls("mail").length;

  test("where the host put it off before the mailbox changed", () => {
    const rig = reconnect(new Rig().start().answer("mail", page([copy(1), copy(2)])));
    rig.answer("list", STORED).answer("mail", page([copy(1), copy(2)]));
    const before = reads(rig);
    rig.advance(10_000).word("m2", "not-now").advance(11_000);
    expect(reads(rig)).toBe(before);
    moved(rig);
    expect(reads(rig)).toBe(before + 1);
    expect(rig.last("mail").request).toEqual(
      expect.objectContaining({
        request: expect.objectContaining({ after: new Map() }),
      })
    );
  });

  test("where the host puts it off after that, while the read waits for a sign-in", () => {
    const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
    rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    moved(rig);
    const before = reads(rig);
    rig.word("m2", "not-now").answer("list", STORED);
    expect(reads(rig)).toBe(before + 1);
  });

  test("nor the read that asks which is the present one, once a mailbox that was left is named again", () => {
    const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
    moved(rig).answer("mail", page([copy(1, { message_id: "x" })], 1n, { mailbox_id: "m2" }));
    const before = reads(rig);
    rig.word("m2", "not-now");
    expect(reads(rig)).toBe(before);
    moved(rig, "m1");
    expect(reads(rig)).toBe(before + 1);
    expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  });

  test("nor does the pause of a copy of the present mailbox hold that read", () => {
    const other = page([copy(1, { message_id: "x" })], 1n, { mailbox_id: "m2" });
    const rig = moved(new Rig().start().answer("mail", page([copy(1), copy(2)])));
    reconnect(rig.answer("mail", other)).answer("list", STORED).answer("mail", other);
    const before = reads(rig);
    rig.word("x", "not-now");
    expect(reads(rig)).toBe(before);
    moved(rig, "m1");
    expect(reads(rig)).toBe(before + 1);
    expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  });

  test("and the message that was put off still comes five seconds later", () => {
    const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
    rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    moved(rig);
    rig.advance(1_000).word("m2", "not-now").answer("list", STORED);
    rig.answer("mail", page([copy(4, { message_id: "m2" })], 4n, { mailbox_id: "m2" }));
    rig.advance(5_999);
    expect(messages(rig)).toEqual(["m1", "m2"]);
    rig.advance(6_000);
    expect(messages(rig)).toEqual(["m1", "m2", "m2"]);
  });
});
