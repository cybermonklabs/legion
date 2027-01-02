import { expect, test } from "bun:test";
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
  session,
} from "../../test/native/session-bench";
import { heartbeatFence, heartbeatMail, status } from "../native/session";
import { ask, PAUSES } from "../native/wait";

const DAY = 86_400_000;

test("HB1: a stationary handled place does not itself request mail", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  for (let now = 90_000; now <= 3_600_000; now += 90_000) {
    rig
      .advance(now)
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(3n) })
      .run();
  }
  expect(rig.calls("mail")).toHaveLength(1);
});

for (const long of [false, true]) {
  test(`HB2: ${long ? "an hour" : "two answers"} of unknown mail observes named beat times without blocking presence`, () => {
    const rig = idle();
    const end = long ? 3_600_000 : 6000;
    for (let now = 0; now < end; now += 3000) {
      rig
        .advance(now)
        .event({
          kind: "heartbeat",
          fence: heartbeatFence(rig.state, rig.now),
          mail: { state: "unknown", retry_after_ms: 3000 },
        })
        .run();
      expect(
        rig.acts.at(-1)?.kind === "beat-by" ||
          rig.acts.some((act) => act.kind === "beat-by" && act.at === now + 3000)
      ).toBe(true);
    }
    if (long)
      expect(
        rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
      ).toHaveLength(1);
    rig
      .advance(end)
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known() })
      .run();
    if (long)
      expect(
        rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-answers")
      ).toHaveLength(1);
    expect(rig.calls("mail")).toHaveLength(1);
  });
}

test("HB2: an unknown mail answer tells the heartbeat its named next time", () => {
  const rig = new Rig().start().answer("mail", page());
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { state: "unknown", retry_after_ms: 3000 },
    })
    .run();
  expect(rig.acts.filter((act) => act.kind === "beat-by")).toEqual([{ kind: "beat-by", at: 3000 }]);
});

test("HB3: service outage delays receipts and topic changes but admits live mail", () => {
  const rig = idle();
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig.word("m1", "handled");
  const counts = [];
  for (const now of [
    5000, 15_000, 35_000, 65_000, 95_000, 125_000, 155_000, 185_000, 215_000, 245_000, 275_000,
    305_000, 335_000, 365_000, 395_000, 425_000, 455_000, 485_000, 515_000, 545_000, 575_000,
    605_000,
  ]) {
    rig.advance(now);
    counts.push(rig.calls("receipt").length);
  }
  expect(counts.at(-1)).toBe(24);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "receipts-silent")
  ).toHaveLength(1);
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: currentReceipt(rig).places });
  rig.answer("list", {
    status: "stored",
    list: { ...list, topics: ["T"] },
    added: [],
    refused: [],
  });
  expect(rig.state.attempts.filter((act) => act.kind === "receipt")).toHaveLength(0);
});

test("HB4: reconnect retries an unreadable call immediately rather than keeping its local pause", () => {
  const rig = new Rig().start();
  rig.event({ kind: "malformed", call: rig.last("mail").call }).run();
  reconnect(rig);
  expect(rig.calls("mail")).toHaveLength(2);
});

for (const lane of ["mail", "receipt"] as const) {
  test(`HB4: ${lane} waits restart at five seconds after a success and one reconnect retry`, () => {
    const rig = lane === "mail" ? new Rig().start() : idle();
    if (lane === "receipt")
      rig
        .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } })
        .run()
        .word("m1", "handled");
    const base = rig.calls(lane).length;
    for (const now of [5000, 15_000, 35_000, 65_000]) rig.advance(now);
    expect(rig.calls(lane)).toHaveLength(base + 4);
    reconnect(rig);
    if (lane === "receipt") {
      expect(rig.calls(lane)).toHaveLength(base + 4);
      rig.answer("mail", page([copy(1)]));
    }
    expect(rig.calls(lane)).toHaveLength(base + 5);
    if (lane === "mail") rig.answer("mail", page());
    else ack(rig);
    const after = rig.calls(lane).length;
    if (lane === "mail")
      rig
        .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
        .run();
    else
      rig
        .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } })
        .run()
        .word("m2", "handled");
    expect(rig.calls(lane)).toHaveLength(after + 1);
    rig.advance(69_999);
    expect(rig.calls(lane)).toHaveLength(after + 1);
    rig.advance(70_000);
    expect(rig.calls(lane)).toHaveLength(after + 2);
  });
}

test("HB4: session calls use the shared wait with a 30 second ceiling", () => {
  let wait = ask(1, 0, () => 0, undefined, PAUSES);
  const pauses = [wait.until];
  for (let call = 2; call <= 5; call++) {
    const now = wait.until;
    wait = ask(call, now, () => 0, wait, PAUSES);
    pauses.push(wait.until - now);
  }
  expect(pauses).toEqual([5000, 10000, 20000, 30000, 30000]);
  let role = ask(1, 0, () => 0);
  for (let call = 2; call <= 5; call++) role = ask(call, role.until, () => 0, role);
  expect(role.until).toBe(83_000);
});

test("HB5: mail thirty-day and receipt ten-millisecond named waits clamp on the wire", () => {
  const rig = idle()
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } })
    .run()
    .word("m1", "handled");
  const receipt = rig.last("receipt");
  rig
    .event({
      kind: "answer",
      call: receipt.call,
      answer: { request_id: "short", refusal: { code: "unavailable", retry_after_ms: 10 } },
    })
    .run();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(2n) })
    .run();
  const read = rig.last("mail");
  rig
    .event({
      kind: "answer",
      call: read.call,
      answer: {
        request_id: "long",
        refusal: { code: "unavailable", retry_after_ms: 30 * 86_400_000 },
      },
    })
    .run();
  const reads = rig.calls("mail").length;
  const receipts = rig.calls("receipt").length;
  rig.advance(999);
  expect(rig.calls("receipt")).toHaveLength(receipts);
  rig.advance(1000);
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
  rig.advance(86_400_000 - 1);
  expect(rig.calls("mail")).toHaveLength(reads);
  rig.advance(86_400_000);
  expect(rig.calls("mail")).toHaveLength(reads + 1);
});

for (const [named, days] of [
  ["one day", 1],
  ["30 days", 30],
] as const)
  test.each(["no change", "a new connection", "new rights"] as const)(
    `HB5: a read that is told to wait ${named} goes after one day at any random part, over %s`,
    (change) => {
      for (const random of [0.001, 0.999]) {
        const rig = idle();
        rig.random = () => random;
        rig
          .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
          .run();
        const refusal = { code: "unavailable", retry_after_ms: days * DAY } as const;
        const answer = { request_id: "long", refusal };
        rig.event({ kind: "answer", call: rig.last("mail").call, answer }).run();
        rig.advance(DAY / 2);
        if (change === "a new connection") reconnect(rig);
        if (change === "new rights")
          rig.event({ kind: "rights" }).event({ kind: "up" }).run().answer("list", STORED);
        const reads = rig.calls("mail").length;
        rig.advance(DAY - 1);
        expect(rig.calls("mail")).toHaveLength(reads);
        rig.advance(DAY);
        expect(rig.calls("mail")).toHaveLength(reads + 1);
      }
    }
  );

test("HB5: another mailbox does not shorten a named mail wait", () => {
  const rig = new Rig().start();
  const first = rig.last("mail");
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "first", refusal: { code: "unavailable", retry_after_ms: 20_000 } },
    })
    .run();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
    .run();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(1n), mailbox_id: "m2" },
    })
    .run();
  expect(rig.calls("mail")).toHaveLength(1);
  rig.advance(19_999);
  expect(rig.calls("mail")).toHaveLength(1);
  rig.advance(20_000);
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.last("mail").request).toEqual({
    verb: "mail",
    request: { mailbox_id: "m2", reach: 1n, after: new Map() },
  });
});

test("HB6: at_host reports only copies actually given, never a buffered page end", () => {
  const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m1", at_host: new Map([[session, 2n]]) });
});

for (const [how, handled, open] of [
  ["higher", 9, 4],
  ["lower", 4, 9],
] as const)
  test(`HB13, second run: what the host has counts under its new number once the restored mailbox has shown it, with the handled message on the ${how} one`, () => {
    const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2)]));
    rig.word("m1", "handled");
    const mail = { ...known(9n), mailbox_id: "m2" };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    expect(heartbeatMail(rig.state)).toEqual({});
    const copies = [copy(handled, { message_id: "m1" }), copy(open, { message_id: "m2" })].sort(
      (a, b) => Number(a.seq - b.seq)
    );
    rig.answer("mail", page(copies, 9n, { mailbox_id: "m2" }));
    expect(messages(rig)).toEqual(["m1", "m2"]);
    const at_host = new Map([[session, 9n]]);
    expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m2", at_host });
  });

for (const by of ["live", "in a page"] as const)
  for (const limit of [16, 1])
    test(`HB13: a message that the host has counts under the highest number that a page or a live copy which the library takes has shown it under, ${by}, with room for ${limit}`, () => {
      const rig = new Rig(limit).start().answer("mail", page([copy(1)]));
      const live = (seq: number, id: string) =>
        rig
          .event({
            kind: "live",
            own: true,
            live: { mailbox_id: "m1", copy: copy(seq, { message_id: id }) },
          })
          .run();
      const again = copy(3, { message_id: "m1" });
      if (by === "live") {
        live(2, "m2");
        live(3, "m1");
      } else {
        live(3, "m1");
        rig.word("m1", "handled").answer("mail", page([copy(2), again], 3n));
      }
      const isDropped = by === "live" && limit === 1;
      const at_host = new Map([[session, isDropped ? 1n : 3n]]);
      expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m1", at_host });
    });

for (const word of ["open", "handled", "not-now"] as const)
  test(`HB13: a message that one page shows under two numbers counts under the higher one once the host has it, ${word}`, () => {
    const copies = [copy(1), copy(2), copy(3, { message_id: "m2" }), copy(4)];
    const rig = new Rig(1).start().answer("mail", page(copies));
    expect(heartbeatMail(rig.state).at_host).toEqual(new Map([[session, 1n]]));
    rig.word("m1", "handled");
    expect(messages(rig)).toEqual(["m1", "m2"]);
    if (word === "not-now") rig.word("m2", word);
    expect(heartbeatMail(rig.state).at_host).toEqual(new Map([[session, 3n]]));
    if (word === "handled") rig.word("m2", word);
    if (word === "handled") expect(messages(rig)).toEqual(["m1", "m2", "m4"]);
    const at_host = new Map([[session, word === "handled" ? 4n : 3n]]);
    expect(heartbeatMail(rig.state).at_host).toEqual(at_host);
  });

test("HB13, second run: each message that the host has put off counts once the new mailbox has shown it, however long ago that was", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  const mail = { ...known(9n), mailbox_id: "m2" };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.word("m1", "not-now").advance(6_000).word("m2", "not-now");
  expect(heartbeatMail(rig.state)).toEqual({});
  const copies = [copy(5), copy(7, { message_id: "m2" }), copy(8, { message_id: "m1" }), copy(9)];
  rig.answer("mail", page(copies, 9n, { mailbox_id: "m2" }));
  const at_host = new Map([[session, 8n]]);
  expect(messages(rig)).toEqual(["m1", "m2", "m5"]);
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m2", at_host });
});

test("HB13: a message that the host has handled is kept no more as one that it has put off", () => {
  const rig = idle();
  for (const seq of [1, 2, 3]) {
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(seq) } }).run();
    rig.word(`m${seq}`, "not-now").advance(rig.now + 6_000);
    expect([...rig.state.putAside.keys()]).toEqual([`m${seq}`]);
    ack(rig.word(`m${seq}`, "handled"));
  }
});

for (const [what, message_id] of [
  ["a handled message", "m1"],
  ["an open message", "m2"],
] as const)
  test(`HB13, second run: ${what} that the host has counts once a page of the restored mailbox shows it, and no live copy counts before`, () => {
    const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2)]));
    rig.word("m1", "handled");
    const live = (seq: number, id: string) =>
      rig
        .event({
          kind: "live",
          own: true,
          live: { mailbox_id: "m2", copy: copy(seq, { message_id: id }) },
        })
        .run();
    live(4, "m9");
    expect(heartbeatMail(rig.state)).toEqual({});
    live(5, message_id);
    expect(heartbeatMail(rig.state)).toEqual({});
    const copies = [copy(4, { message_id: "m9" }), copy(5, { message_id })];
    rig.answer("mail", page(copies, 5n, { mailbox_id: "m2" }));
    const at_host = new Map([[session, 5n]]);
    expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m2", at_host });
    expect(messages(rig)).toEqual(["m1", "m2", "m9"]);
  });

test("HB13: a message that was put off counts under the higher number that a page shows it under", () => {
  const rig = new Rig(1).start().answer("mail", page([copy(1), copy(2)]));
  rig.word("m1", "not-now");
  reconnect(rig).answer("mail", page([copy(2), copy(3, { message_id: "m1" })], 3n));
  const at_host = new Map([[session, 3n]]);
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m1", at_host });
});

test("HB13: so does one that was put off long before the last put-off and has not come again", () => {
  const rig = new Rig(3).start().answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m1", "not-now").advance(6_000);
  rig.word("m2", "not-now");
  expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
  reconnect(rig).answer("mail", page([copy(2), copy(3), copy(4, { message_id: "m1" })], 4n));
  const at_host = new Map([[session, 4n]]);
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m1", at_host });
});

test("HB13, second run: so does one that was put off after the restore and has left the row", () => {
  const rig = new Rig(1).start().answer("mail", page([copy(1)]));
  const mail = { ...known(9n), mailbox_id: "m2" };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.word("m1", "not-now");
  const copies = [copy(4, { message_id: "m9" }), copy(9, { message_id: "m1" })];
  rig.answer("mail", page(copies, 9n, { mailbox_id: "m2" }));
  expect(messages(rig)).toEqual(["m1", "m9"]);
  const at_host = new Map([[session, 9n]]);
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m2", at_host });
});

test("HB7: the first put-off time survives repeated connection changes", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "not-now");
  for (const now of [50_000, 100_000]) {
    rig.now = now;
    reconnect(rig).answer("mail", page([copy(1)]));
    rig.word("m1", "not-now");
  }
  rig.advance(120_000);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
});

test("HB7: unacknowledged reads keep the first standstill time through connection changes", () => {
  const rig = new Rig().start();
  for (const now of [50_000, 100_000, 150_000, 200_000]) {
    rig.now = now;
    reconnect(rig);
  }
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
});

test("HB7: without rights an unanswered read does not count as standing mail", () => {
  const rig = new Rig().start().event({ kind: "no-rights" }).run();
  rig.advance(120_000);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toEqual([]);
});

test("HB7: no-rights suppresses the mail watch until rights return", () => {
  const rig = idle().event({ kind: "no-rights" }).run();
  rig.advance(120_000);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toHaveLength(0);
});

test("HB8: status distinguishes live delivery, pages, read reasons and movement", () => {
  const rig = idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(2n) })
    .run()
    .answer("mail", page([copy(1), copy(2)]));
  rig.word("m1", "handled").word("m2", "handled");
  ack(rig);
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(3) } }).run();
  expect(status(rig.state)).toMatchObject({
    live: 1,
    page: 2,
    reads: { "from-place": 1, reach: 1 },
    movedAt: 0,
    answered: { seq: 2n },
  });
});

test("HB8: five missed live deliveries and three restored live copies have separate counters", () => {
  const rig = idle();
  for (let n = 1; n <= 5; n++) {
    rig
      .advance(n * 90_000)
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: known(BigInt(n)),
      })
      .run()
      .answer("mail", page([copy(n)]));
    rig.word(`m${n}`, "handled");
    ack(rig);
  }
  expect(status(rig.state)).toMatchObject({
    page: 5,
    live: 0,
    reads: { "from-place": 1, reach: 5 },
  });
  for (let n = 6; n <= 8; n++)
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(n) } }).run();
  expect(status(rig.state)).toMatchObject({ page: 5, live: 3 });
});

test("HB9: unreadable heartbeat mail stands still without asking before the regular beat", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page())
    .answer("receipt", {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
    });
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now) }).run();
  rig.advance(120_000);
  expect(rig.acts.filter((act) => act.kind === "beat-by")).toEqual([]);
  expect(rig.acts).toContainEqual({ kind: "tell", notice: { kind: "mail-silent", since: 0 } });
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known() }).run();
  expect(rig.acts).toContainEqual({ kind: "tell", notice: { kind: "mail-answers" } });
});
