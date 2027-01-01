import { expect, test } from "bun:test";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  gap,
  giveGap,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  saveAll,
  session,
  zero,
} from "../../test/native/session-bench";
import { heartbeatFence, heartbeatMail, openCalls, status } from "../native/session";

test("LV1: consecutive live copies are given without reading each one", () => {
  const rig = new Rig().start().answer("mail", page());
  for (const seq of [1, 2, 3])
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(seq) } }).run();
  expect(
    rig
      .given()
      .map((act) =>
        act.kind === "give" && act.item.kind === "message" ? act.item.mail.message_id : "other"
      )
  ).toEqual(["m1", "m2", "m3"]);
  expect(rig.calls("mail")).toHaveLength(1);
});

test("LV2: a hole drops live text, names reach, and honors the page wait", () => {
  const rig = new Rig().start().answer("mail", page([], 40n));
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(42) } }).run();
  expect(messages(rig)).toEqual([]);
  expect(rig.state.row.entries).toEqual([]);
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      verb: "mail",
      request: expect.objectContaining({ reach: 42n, after: new Map([[session, 40n]]) }),
    })
  );
  rig.answer("mail", page([], 40n, { retry_after_ms: 1000 }));
  const count = rig.calls("mail").length;
  rig.advance(999);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(1000).answer("mail", page([copy(41), copy(42)]));
  expect(messages(rig)).toEqual(["m41", "m42"]);
});

test("LV3: a lost last live message is recovered from heartbeat reach", () => {
  const rig = idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
    .run();
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { reach: 1n } });
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
});

test("LV4: full host calls drop live copies and coalesce one read after a slot opens", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 16 }, (_, at) => copy(at + 1))));
  for (let seq = 17; seq <= 20; seq++)
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(seq) } }).run();
  expect(rig.calls("mail")).toHaveLength(1);
  expect(messages(rig)).toHaveLength(16);
  expect(rig.state.row.entries).toHaveLength(16);
  rig.word("m1", "handled");
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { reach: 20n } });
  rig.answer("mail", page([copy(17), copy(18), copy(19), copy(20)]));
  expect(messages(rig).at(-1)).toBe("m17");
});

test("LV5: a partially delivered page holds back a fitting live copy", () => {
  const rig = new Rig(5)
    .start()
    .answer("mail", page(Array.from({ length: 20 }, (_, at) => copy(at + 1))));
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(21) } }).run();
  expect(messages(rig)).toEqual(["m1", "m2", "m3", "m4", "m5"]);
  for (let seq = 1; seq <= 16; seq++) rig.word(`m${seq}`, "handled");
  expect(messages(rig)).toEqual(Array.from({ length: 20 }, (_, at) => `m${at + 1}`));
  rig.answer("mail", page([copy(21)]));
  expect(messages(rig).at(-1)).toBe("m21");
});

test("LV7: a first live mailbox identity does not cancel the first page in flight", () => {
  const rig = new Rig().start();
  const first = rig.last("mail");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(rig.calls("mail")).toHaveLength(1);
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "first", result: page([copy(1)]) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1"]);
});

test("LV7: live mail before the first page is discarded and remembered as reach", () => {
  const rig = new Rig().start();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(rig.given()).toEqual([]);
  rig.answer("mail", page([copy(1)]));
  expect(rig.given()).toHaveLength(1);
});

test("LV8: old-list live text after shrinking rights is dropped and judged by a page", () => {
  const rig = idle().event({ kind: "rights" }).event({ kind: "up" }).run();
  rig.answer("list", { status: "stored", list: { ...list, list_seq: 2n }, added: [], refused: [] });
  rig.answer("mail", page([], 40n));
  ack(rig);
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(41, { list_seq: 1n }) },
    })
    .run();
  expect(messages(rig)).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(3);
  rig.answer("mail", page([], 41n));
  expect(messages(rig)).toEqual([]);
});

test("LV9: unknown live kind is a newer-format word before refusal and following mail goes on", () => {
  const rig = idle();
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(1, { kind: "newer_format", word: "future_kind" }) },
    })
    .run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  expect(rig.given()[0]).toMatchObject({
    item: { kind: "unreadable", messageId: "m1", reason: { kind: "newer_format" } },
  });
  expect(messages(rig)).toEqual(["m2"]);
  expect(rig.calls("refuse")).toHaveLength(0);
  const word = rig.given()[0];
  if (word?.kind !== "give") throw new Error("no word");
  rig.event({ kind: "word", call: word.call, word: "handled" }).run();
  expect(rig.last("refuse").request).toMatchObject({
    verb: "refuse",
    request: { seq: 1n, reason: { kind: "newer_format" } },
  });
});

test("LV10: the mailbox before header, not the NATS stream header, detects a lost copy after new rights", () => {
  const rig = idle().event({ kind: "rights" }).event({ kind: "up" }).run();
  rig
    .answer("list", { status: "stored", list, added: [], refused: [] })
    .answer("mail", page([], 42n));
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(44) } }).run();
  expect(messages(rig)).toEqual([]);
  expect(rig.last("mail").request).toMatchObject({ request: { reach: 44n } });
  rig.answer("mail", page([copy(43), copy(44)]));
  expect(messages(rig)).toEqual(["m43", "m44"]);
});

test("LV11: a live gap is read and its notice precedes the following copy", () => {
  const rig = new Rig().start().answer("mail", page([], 40n));
  ack(rig);
  rig
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: { kind: "gap", seq: 41n } } })
    .run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(42) } }).run();
  expect(rig.calls("refuse")).toEqual([]);
  expect(rig.given()).toEqual([]);
  rig.answer("mail", page([copy(42)], 42n, { gaps: [gap()] }));
  expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
    "gap",
    "message",
  ]);
  rig.word("m42", "handled");
  ack(rig);
  const notice = rig.given()[0];
  if (notice === undefined) throw new Error("no gap");
  rig.event({ kind: "word", call: notice.call, word: "handled" }).run();
  expect(rig.last("receipt").request).toEqual(
    expect.objectContaining({
      request: expect.objectContaining({
        places: new Map([[session, { seq: 42n, log_seq: 420n, log_id: "l1" }]]),
        gaps: [gapIdOf(gap())],
      }),
    })
  );
});

const placesOf = (rig: Rig) =>
  rig.calls("receipt").map(({ request }) => {
    if (request.verb !== "receipt") throw new Error("no receipt");
    return request.request.places.get(session)?.seq ?? 0n;
  });

test.each([
  { when: "before", kinds: ["gap", "message"] },
  { when: "after", kinds: ["message", "gap"] },
])("rule 4: a live gap $when a message at its number holds the place until a page", ({ kinds }) => {
  const rig = new Rig().start().answer("mail", page([], 40n));
  ack(rig);
  for (const kind of kinds)
    comes(rig, kind === "gap" ? { kind: "gap", seq: 41n } : copy(41, { before: 40n })).run();
  rig.word("m41", "handled");
  expect(placesOf(rig).every((seq) => seq <= 40n)).toBe(true);
  rig.answer("mail", page([copy(41)], 41n, { gaps: [gap()] }));
  giveGap(rig, "handled");
  saveAll(rig);
  ack(rig);
  expect(placesOf(rig).at(-1)).toBe(41n);
});

test("GP10 and rule 4: a gap that only a dropped page has named holds the place until a page goes over it", () => {
  const rig = idle();
  saveAll(rig);
  beat(rig, known(40n)).answer("mail", page([], 40n));
  ack(rig);
  beat(rig, { ...known(40n), gaps: true });
  const late = rig.last("mail");
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  answerTo(rig, late, { result: page([], 40n, { gaps: [{ ...gap(), last_lost: 41n }] }) });
  comes(rig, copy(41, { before: 40n })).run();
  if (messages(rig).includes("m41")) rig.word("m41", "handled");
  expect(placesOf(rig).every((seq) => seq <= 40n)).toBe(true);
});

test("LV12: a restored live identity replaces the in-flight read without either old reach", () => {
  const rig = new Rig().start().answer("mail", page([], 48_213n));
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(48_220) } }).run();
  const previousRead = rig.last("mail");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m2", copy: copy(48_214) } }).run();
  expect(rig.calls("mail")).toHaveLength(2);
  rig
    .event({
      kind: "answer",
      call: previousRead.call,
      answer: { request_id: "old", result: page([], 48_220n) },
    })
    .run();
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  expect(messages(rig)).toEqual([]);
  expect(rig.state.mailbox.reach).toBe(0n);
  rig.answer(
    "mail",
    page([copy(47_499), copy(47_500)], 47_500n, {
      mailbox_id: "m2",
      gaps: [{ ...gap(), mailbox_id: "m2" }],
    })
  );
  expect(rig.given().map(({ item }) => item.kind)).toEqual(["gap", "message", "message"]);
  expect(messages(rig)).toEqual(["m47499", "m47500"]);
});

test("LV12: other_mailbox discards the old read and sends an unnumbered one", () => {
  const rig = beat(new Rig().start().answer("mail", page()), known(2n));
  const reads = rig.calls("mail").length;
  answerTo(rig, rig.last("mail"), { refusal: { code: "other_mailbox", mailbox_id: "m2" } });
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  rig.answer(
    "mail",
    page([copy(1), copy(2)], 2n, { mailbox_id: "m2", gaps: [{ ...gap(), mailbox_id: "m2" }] })
  );
  expect(rig.given().map(({ item }) => item.kind)).toEqual(["gap", "message", "message"]);
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

test("LV12: a stale page of the new mailbox still names the wait before its reset read", () => {
  const rig = new Rig().start();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known() }).run();
  const older = rig.last("mail");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m2", copy: copy(1) } }).run();
  const count = rig.calls("mail").length;
  rig
    .event({
      kind: "answer",
      call: older.call,
      answer: {
        request_id: "older",
        result: page([], 0n, { mailbox_id: "m2", retry_after_ms: 2000 }),
      },
    })
    .run();
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(1999);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(2000);
  expect(rig.calls("mail")).toHaveLength(count + 1);
});

test("LV12: a mailbox restore waits for the one in-flight read then replaces its stale page", () => {
  const rig = idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
    .run();
  const old = rig.last("mail");
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), mailbox_id: "m2" },
    })
    .run();
  expect(rig.calls("mail")).toHaveLength(2);
  expect(openCalls(rig.state).has(old.call)).toBe(true);
  rig
    .event({
      kind: "answer",
      call: old.call,
      answer: { request_id: "old", result: page([copy(1)]) },
    })
    .run();
  expect(messages(rig)).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(3);
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
});

test("LV12: a lost answer after a reset repeats at the original five-second bound", () => {
  const rig = idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
    .run();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), mailbox_id: "m2" },
    })
    .run();
  rig.advance(4999);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.advance(5000);
  expect(rig.calls("mail")).toHaveLength(3);
  expect([...openCalls(rig.state)]).toHaveLength(2);
});

test("LV12: a page-specific wait ends with its mailbox identity", () => {
  const rig = new Rig().start().answer("mail", page([], 0n, { retry_after_ms: 20_000 }));
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), mailbox_id: "m2" },
    })
    .run();
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
});

test("LV13: reconnect retains open host calls and ignores late old read answers", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  const old = rig.last("mail");
  reconnect(rig).answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig
    .event({
      kind: "answer",
      call: old.call,
      answer: { request_id: "old", result: page([copy(4)]) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1", "m2", "m3", "m4"]);
  expect(rig.calls("mail")).toHaveLength(2);
});

for (const double of [false, true]) {
  test(`LV13: two hours of replacement connections ${double ? "with a duplicate old live copy" : "without an old live copy"} keep open host calls once`, () => {
    const rig = new Rig().start().answer("mail", page([copy(38), copy(39), copy(40)]));
    let highest = 40;
    for (let now = 9 * 60_000; now <= 2 * 3_600_000; now += 9 * 60_000) {
      highest += 1;
      rig.now = now;
      const connection = rig.state.version;
      if (double)
        rig
          .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(highest) } })
          .run();
      const receipts = rig.calls("receipt").length;
      reconnect(rig);
      expect(rig.calls("receipt")).toHaveLength(receipts);
      rig.answer("mail", page([copy(38), copy(39), copy(40), copy(highest)]));
      if (double)
        rig
          .event({
            kind: "live",
            connection,
            own: true,
            live: { mailbox_id: "m1", copy: copy(highest) },
          })
          .run();
      rig.word(`m${highest}`, "handled");
      if (rig.calls("receipt").length > receipts) ack(rig);
    }
    expect(messages(rig).filter((id) => ["m38", "m39", "m40"].includes(id))).toEqual([
      "m38",
      "m39",
      "m40",
    ]);
    expect(new Set(messages(rig)).size).toBe(messages(rig).length);
    expect(rig.calls("mail")).toHaveLength(14);
  });
}

test("LV14: damaged live headers retain only a readable own mailbox number", () => {
  const rig = idle();
  rig.event({ kind: "live-unreadable", own: true }).run();
  expect(rig.calls("mail")).toHaveLength(1);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 2n } }).run();
  expect(rig.calls("refuse")).toEqual([]);
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { reach: 2n } });
});

for (const header of ["Envoy-Mailbox-Before", "Envoy-List-Seq", "Envoy-Message-Id"]) {
  test(`LV14: unreadable ${header} raises reach without a refusal`, () => {
    const rig = idle();
    rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 1n } }).run();
    expect(rig.last("mail").request).toMatchObject({ request: { reach: 1n } });
    expect(rig.calls("refuse")).toHaveLength(0);
    rig.answer("mail", page([copy(1)]));
    expect(messages(rig)).toEqual(["m1"]);
  });
}

test("LV15: a copy under the subject of another session raises no number at the host", () => {
  const rig = idle();
  comes(rig, copy(1));
  const before = heartbeatMail(rig.state);
  const live = { mailbox_id: "m1", copy: { ...copy(5), message_id: copy(1).message_id } };
  rig.event({ kind: "live", own: false, live }).run();
  expect(heartbeatMail(rig.state)).toEqual(before);
});

test("LV15: foreign live mailbox subjects change no number and start no read", () => {
  const rig = idle();
  rig.event({ kind: "live", own: false, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(rig.given()).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(1);
  expect(status(rig.state)).toMatchObject({ number: zero, reach: 0n, dropped: 1 });
});
