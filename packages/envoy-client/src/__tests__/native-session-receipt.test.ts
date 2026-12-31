import { expect, test } from "bun:test";
import {
  ack,
  copy,
  currentReceipt,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  session,
} from "../../test/native/session-bench";
import { SessionMailbox, SessionRecord } from "../../test/native/session-record";
import { heartbeatFence, openCalls } from "../native/session";

function orders(left: readonly number[]): readonly (readonly number[])[] {
  return left.length === 0
    ? [[]]
    : left.flatMap((number) =>
        orders(left.filter((other) => other !== number)).map((rest) => [number, ...rest])
      );
}

for (const order of orders([1, 2, 3, 4, 5])) {
  test(`RC1: answer order ${order.join(",")} preserves the prefix after every receipt and crash`, () => {
    const all = [copy(1), copy(2), copy(3), copy(4), copy(5)];
    const rig = new Rig().start().answer("mail", page(all));
    const done = new Set<number>();
    let receiptCount = 0;
    for (const number of order) {
      done.add(number);
      rig.word(`m${number}`, number === 2 || number === 5 ? "handled-before" : "handled");
      while (rig.calls("receipt").length > receiptCount) {
        receiptCount += 1;
        const request = currentReceipt(rig);
        const at = Number(request.places.get(session)?.seq ?? 0n);
        expect(
          all.filter((mail) => Number(mail.seq) <= at).every((mail) => done.has(Number(mail.seq)))
        ).toBe(true);
        const expected = [1, 2, 3, 4, 5].find((seq) => !done.has(seq)) ?? 6;
        expect(at).toBeLessThan(expected);
        const restarted = new Rig()
          .start()
          .answer("mail", page(all.filter(({ seq }) => Number(seq) > at)));
        for (const given of [...messages(restarted)]) {
          if (done.has(Number(given.slice(1)))) restarted.word(given, "handled-before");
        }
        expect(messages(restarted).filter((id) => !done.has(Number(id.slice(1))))).toEqual(
          all
            .filter(({ seq }) => Number(seq) > at && !done.has(Number(seq)))
            .map(({ message_id }) => message_id)
        );
        ack(rig);
      }
    }
    expect(rig.state.mailbox.answered?.seq).toBe(5n);
    expect(messages(rig)).toEqual(["m1", "m2", "m3", "m4", "m5"]);
  });
}

test("RC1: a receipt cannot pass an open copy and handled can lie beyond the place", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m3", "handled");
  expect(rig.last("receipt").request).toEqual(
    expect.objectContaining({
      verb: "receipt",
      request: expect.objectContaining({
        places: new Map(),
        handled: expect.objectContaining({ message_id: "m3", log_seq: 30n, log_id: "l1" }),
      }),
    })
  );
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map() });
  rig.word("m1", "handled");
  expect(rig.last("receipt").request).toEqual(
    expect.objectContaining({
      verb: "receipt",
      request: expect.objectContaining({
        places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
      }),
    })
  );
});

test("RC2: forty copies behind a never-ending first call are given once with sixteen slots", () => {
  const all = Array.from({ length: 41 }, (_, n) => copy(n + 1));
  const rig = new Rig().start().answer("mail", page(all));
  for (let seq = 2; seq <= 41; seq++) {
    expect(
      rig.state.row.entries.filter(({ place }) => place.kind === "open").length
    ).toBeLessThanOrEqual(16);
    rig.word(`m${seq}`, seq <= 31 ? "handled-before" : "handled");
    if (
      rig.calls("receipt").length > 0 &&
      rig.state.attempts.some(({ kind }) => kind === "receipt")
    ) {
      expect(currentReceipt(rig).places.get(session)?.seq ?? 0n).toBe(0n);
      ack(rig);
    }
  }
  expect(messages(rig)).toHaveLength(41);
  reconnect(rig).answer("mail", page(all));
  expect(messages(rig)).toHaveLength(41);
  expect(rig.acts.filter((act) => act.kind === "line" && act.what === "unsafe-receipt")).toEqual(
    []
  );
});

test("RC4: a timed-out receipt is replaced by one newest collected place", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig.word("m1", "handled").word("m2", "handled").word("m3", "handled").word("m4", "handled");
  expect(rig.calls("receipt")).toHaveLength(1);
  rig.advance(5000);
  expect(rig.calls("receipt")).toHaveLength(2);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(4n);
});

test("RC4: an older receipt answer keeps the newer try's wait while another copy collects", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  rig.word("m1", "handled");
  const older = rig.last("receipt");
  rig.advance(5000);
  const newer = rig.last("receipt");
  rig.word("m2", "handled");
  const count = rig.calls("receipt").length;
  const result = { mailbox_id: "m1", log_id: "l1", places: currentReceipt(rig).places };
  rig.event({ kind: "answer", call: older.call, answer: { request_id: "older", result } }).run();
  expect(rig.calls("receipt")).toHaveLength(count);
  expect(openCalls(rig.state).has(newer.call)).toBe(true);
  ack(rig);
  expect(rig.calls("receipt")).toHaveLength(count + 1);
  expect(currentReceipt(rig).places.values().next().value?.seq).toBe(2n);
});

test("RC4: a receipt answered below its sent place retries the newest place with growing pauses", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  for (const [answeredAt, nextAt] of [
    [100, 5000],
    [5100, 15_000],
    [15_100, 35_000],
  ] as const) {
    rig.advance(answeredAt);
    const count = rig.calls("receipt").length;
    rig.answer("receipt", {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]),
    });
    rig.advance(nextAt - 1);
    expect(rig.calls("receipt")).toHaveLength(count);
    rig.advance(nextAt);
    expect(rig.calls("receipt")).toHaveLength(count + 1);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  }
});

for (const recorded of [false, true]) {
  test(`RC5: a pending receipt never precedes the reconnect's first page that counts, which ${recorded ? "already records" : "does not record"} its handled id`, () => {
    const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
    rig.word("m1", "handled");
    reconnect(rig).word("m2", "not-now");
    const first = page(
      [copy(2)],
      2n,
      recorded ? { host_handled: { message_id: "m1", log_seq: 10n, log_id: "l1" } } : {}
    );
    rig.answer("mail", first);
    expect(rig.calls("receipt")).toHaveLength(1);
    rig.advance(5_000).answer("mail", first);
    expect(rig.calls("receipt")).toHaveLength(2);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    expect(currentReceipt(rig).handled?.message_id).toBe(recorded ? undefined : "m1");
  });
}

test("RC5: a copy put off before the new first page does not let the owed receipt go", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6)]));
  ack(rig.word("m5", "handled"));
  const before = rig.calls("receipt").length;
  rig.event({ kind: "down" }).event({ kind: "up" }).word("m6", "not-now").advance(5000);
  expect(rig.calls("receipt")).toHaveLength(before);
  rig.answer("mail", page([copy(4), copy(6)]));
  expect(messages(rig)).toEqual(["m5", "m6", "m4", "m6"]);
  rig.word("m6", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq ?? 0n).toBeLessThan(6n);
});

for (const limited of [false, true]) {
  test(`RC6: new rights expose the hidden copy ${limited ? "after a short first page with a wait" : "in the first page"} before an old receipt can pass it`, () => {
    const rig = new Rig().start().answer("mail", page([copy(5), copy(7)], 7n));
    rig.word("m5", "handled").word("m7", "handled");
    rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    const before = rig.calls("receipt").length;
    rig.answer("list", { status: "stored", list, added: [], refused: [] });
    expect(rig.calls("receipt")).toHaveLength(before);
    rig.answer(
      "mail",
      limited
        ? page([copy(5)], 5n, { retry_after_ms: 1000 })
        : page([copy(5), copy(6), copy(7)], 7n)
    );
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(5n);
    if (limited) rig.advance(1000).answer("mail", page([copy(6), copy(7)], 7n));
    expect(messages(rig)).toEqual(["m5", "m7", "m6"]);
    ack(rig);
    rig.word("m6", "handled");
    ack(rig);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(7n);
  });
}

test("RC7: refusal is retried after a first page without another host call", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m2", "never");
  expect(rig.calls("refuse")).toHaveLength(1);
  reconnect(rig);
  expect(rig.calls("refuse")).toHaveLength(1);
  rig.answer("mail", page([copy(1), copy(2), copy(3)]));
  expect(rig.calls("refuse")).toHaveLength(2);
  expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
  rig.answer("refuse", { status: "not_here" });
  rig.word("m1", "handled").word("m3", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
  ack(rig);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
});

for (const status of ["refused", "not_here", "future_status"]) {
  test(`RC7: ${status} alone settles a host refusal and never enters handled`, () => {
    const rig = new Rig().start().answer("mail", page([copy(1)]));
    rig.word("m1", "never");
    expect(rig.calls("receipt")).toHaveLength(0);
    rig.answer("refuse", { status });
    expect(rig.calls("receipt")).toHaveLength(1);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    expect(currentReceipt(rig).handled).toBeNull();
    expect(rig.state.refusals.pending.size).toBe(0);
    const tells = rig.acts.filter(({ kind }) => kind === "tell");
    ack(rig).advance(600_000);
    expect(rig.calls("refuse")).toHaveLength(1);
    expect(rig.acts.filter(({ kind }) => kind === "tell")).toEqual(tells);
  });
}

test.each([
  { what: "never", word: "never" as const, reason: { kind: "host_refused" } },
  {
    what: "a case",
    word: { never: "other_session" as const },
    reason: { kind: "agent_input_refused", case: "other_session" },
  },
  {
    what: "a case on a value that can be called",
    word: Object.assign(() => {}, { never: "other_session" as const }),
    reason: { kind: "agent_input_refused", case: "other_session" },
  },
])("RC7: $what from the host goes out as a refusal with its reason", ({ word, reason }) => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", word);
  expect(rig.calls("receipt")).toHaveLength(0);
  expect(rig.calls("refuse")).toMatchObject([{ request: { request: { reason } } }]);
});

test("RC7: a refused message that a page shows once more under a higher number is not refused again", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "never").answer("refuse", { status: "refused" });
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(5n) })
    .run();
  expect(rig.last("mail").request).toEqual(
    expect.objectContaining({
      request: expect.objectContaining({ after: new Map([[session, 1n]]) }),
    })
  );
  const places = new Map([[session, { seq: 5n, log_seq: 50n, log_id: "l1" }]]);
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places });
  rig.answer("mail", page([copy(5, { message_id: "m1" })], 5n));
  expect(rig.calls("refuse")).toHaveLength(1);
  expect(rig.state.refusals.pending.size).toBe(0);
});

test("RC8: last handled is told before any message, once at the start", () => {
  const rig = new Rig()
    .start()
    .answer(
      "mail",
      page([copy(6)], 6n, { host_handled: { message_id: "known", log_id: "l1", log_seq: 900n } })
    );
  const told = rig.acts.findIndex(
    (act) => act.kind === "tell" && act.notice.kind === "last-handled"
  );
  const given = rig.acts.findIndex((act) => act.kind === "give");
  expect(told).toBeGreaterThan(-1);
  expect(told).toBeLessThan(given);
  reconnect(rig).answer(
    "mail",
    page([copy(6)], 6n, { host_handled: { message_id: "known", log_id: "l1", log_seq: 900n } })
  );
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "last-handled")
  ).toHaveLength(1);
});

for (const knows of [true, false]) {
  test(`${knows ? "RC8" : "RC9"}: startup highest handled id reaches the host ${knows ? "already known" : "absent from its restored record"}`, () => {
    const rig = new Rig().start().answer(
      "mail",
      page([copy(1)], 1n, {
        host_handled: { message_id: "highest", log_id: "l1", log_seq: 900n },
      })
    );
    const notices = rig.acts.flatMap((act) =>
      act.kind === "tell" && act.notice.kind === "last-handled" ? [act.notice.messageId] : []
    );
    expect(notices).toEqual(["highest"]);
    const record = new Set(knows ? ["highest"] : []);
    expect(notices.filter((id) => !record.has(id))).toEqual(knows ? [] : ["highest"]);
  });
}

test("LO2: a handled copy of a log that is gone is told once, though the service keeps another", () => {
  const before = { session, seq: 0n, log_id: "l0", log_seq: 20n, message_id: "m0" };
  const rig = new Rig().start().answer("mail", page([copy(1)], 1n, { host_handled: before }));
  rig.word("m1", "handled");
  expect(currentReceipt(rig).handled).toMatchObject({ message_id: "m1", log_id: "l1" });
  const places = new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]);
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l2", places });
  rig.advance(rig.now + 60_000);
  expect(rig.calls("receipt")).toHaveLength(1);
});

test("RC12: project_removed is automatic, not handled by the host", () => {
  const rig = new Rig().start().answer("mail", page([copy(1, { kind: "project_removed" })]));
  expect(rig.given()).toEqual([]);
  expect(rig.acts).toContainEqual({ kind: "project-removed", messageId: "m1", project: "ACME" });
  expect(rig.last("receipt").request).toEqual(
    expect.objectContaining({
      verb: "receipt",
      request: expect.objectContaining({
        handled: null,
        places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
      }),
    })
  );
});

test("RC12: a refused unreadable copy never replaces the host's actual handled id", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(5), copy(6, { kind: "newer_format", word: "future" })]));
  rig.word("m5", "handled");
  const act = rig.given().find((act) => act.kind === "give" && act.item.kind === "unreadable");
  if (act?.kind !== "give") throw new Error("word missing");
  rig
    .event({ kind: "word", call: act.call, word: "handled" })
    .run()
    .answer("refuse", { status: "refused" });
  ack(rig);
  expect(currentReceipt(rig).handled?.message_id ?? rig.state.handledAnswered?.message_id).toBe(
    "m5"
  );
});

test("RC12.1: restart compares the receipted handled id with the host's saved messages", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  const mailbox = new SessionMailbox();
  const rig = host.start().answer("list", { status: "stored", list, added: [], refused: [] });
  host.saveAll(rig);
  rig.answer("mail", page([copy(5), copy(6, { kind: "newer_format", word: "future" })]));
  host.handle(rig, "m5");
  const word = rig.given().find(({ item }) => item.kind === "unreadable");
  if (word === undefined) throw new Error("missing unreadable word");
  rig
    .event({ kind: "word", call: word.call, word: "handled" })
    .run()
    .answer("refuse", { status: "refused" });
  mailbox.receipt(rig);
  mailbox.receipt(rig);
  const restart = host.start().answer("list", { status: "stored", list, added: [], refused: [] });
  mailbox.read(restart, page([], 6n));
  const notices = restart.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === "last-handled" ? [act.notice.messageId] : []
  );
  expect(notices).toEqual(["m5"]);
  expect(notices.filter((id) => !host.handled.has(id))).toEqual([]);
});

for (const hiddenTail of [false, true]) {
  test(`RC13: ${hiddenTail ? "hidden-only tail carries page through log position" : "unfinished copy keeps prefix log position separate from highest handled"}`, () => {
    const rig = new Rig().start().answer(
      "mail",
      hiddenTail
        ? page([copy(5, { log_seq: 900n })], 7n, {
            through: new Map([[session, { seq: 7n, log_seq: 912n, log_id: "l1" }]]),
          })
        : page([copy(5, { log_seq: 900n }), copy(6, { log_seq: 905n }), copy(7, { log_seq: 910n })])
    );
    if (!hiddenTail) rig.word("m7", "handled");
    if (!hiddenTail) ack(rig);
    rig.word("m5", "handled");
    expect(currentReceipt(rig).places.get(session)).toEqual({
      seq: hiddenTail ? 7n : 5n,
      log_seq: hiddenTail ? 912n : 900n,
      log_id: "l1",
    });
    if (!hiddenTail) expect(rig.state.handledAnswered?.log_seq).toBe(910n);
  });
}

test("RC14: an empty visible page is receipted immediately with its own through", () => {
  const rig = new Rig().start().answer("mail", page([], 43n));
  expect(rig.calls("receipt")).toHaveLength(1);
  expect(rig.last("receipt").request).toEqual(
    expect.objectContaining({
      verb: "receipt",
      request: expect.objectContaining({
        handled: null,
        places: new Map([[session, { seq: 43n, log_seq: 430n, log_id: "l1" }]]),
      }),
    })
  );
  ack(rig);
  for (let hour = 1; hour <= 73; hour++)
    rig
      .advance(hour * 3_600_000)
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: known(43n),
      })
      .run();
  expect(rig.calls("mail")).toHaveLength(1);
  expect(rig.given()).toEqual([]);
});

for (const hole of [false, true]) {
  test(`RC15: a known duplicate ${hole ? "cannot cross a missing live predecessor" : "keeps its highest new number until the answered place covers it"}`, () => {
    const rig = new Rig().start().answer("mail", page([copy(40, { message_id: "X" }), copy(41)]));
    if (hole) {
      rig
        .event({
          kind: "live",
          own: true,
          live: { mailbox_id: "m1", copy: copy(43, { message_id: "X" }) },
        })
        .run();
      expect(rig.last("mail").request).toMatchObject({ request: { reach: 43n } });
      expect(messages(rig)).toEqual(["X", "m41"]);
      rig.answer("mail", page([copy(42), copy(43, { message_id: "X" })], 43n));
      expect(messages(rig)).toEqual(["X", "m41", "m42"]);
    } else {
      rig
        .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(45n) })
        .run();
      rig.answer("mail", page([copy(42), copy(43), copy(44), copy(45, { message_id: "X" })], 45n));
      rig.word("X", "handled");
      ack(rig);
      for (const seq of [41, 42, 43, 44]) rig.word(`m${seq}`, "handled");
      ack(rig);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(45n);
      expect(messages(rig).filter((id) => id === "X")).toHaveLength(1);
    }
  });
}

for (const alone of ["own", "answered"] as const)
  test(`RC15: a handled message that comes back is not given again while the ${alone} place alone has passed its number`, () => {
    const rig = new Rig()
      .start()
      .answer("mail", page([copy(1), copy(2), copy(3, { message_id: "X" })]));
    rig.word("m1", "handled").word("X", "handled");
    if (alone === "own") rig.word("m2", "handled");
    const seq = alone === "own" ? 1n : 3n;
    const places = new Map([[session, { seq, log_seq: seq * 10n, log_id: "l1" }]]);
    for (let n = 0; n < 2; n++) rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places });
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(alone === "own" ? 3n : 1n);
    rig
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(4n) })
      .run();
    rig.answer("mail", page([copy(4, { message_id: "X" })], 4n));
    expect(messages(rig)).toEqual(["m1", "m2", "X"]);
  });

for (const recorded of ["lower", "absent"] as const) {
  test(`RC12: records restored to ${recorded} host_handled are repaired by the highest handled id after the first page`, () => {
    const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
    rig.word("m1", "handled");
    ack(rig);
    rig.word("m2", "handled");
    ack(rig);
    const before = rig.calls("receipt").length;
    reconnect(rig).answer(
      "mail",
      page(
        [],
        2n,
        recorded === "lower"
          ? {
              host_handled: { message_id: "m1", log_seq: 10n, log_id: "l1" },
            }
          : {}
      )
    );
    expect(rig.calls("receipt")).toHaveLength(before + 1);
    expect(currentReceipt(rig).handled).toMatchObject({
      message_id: "m2",
      log_seq: 20n,
      log_id: "l1",
    });
  });
}

test("RC12: a numbered page does not replace the service's recorded handled id", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  ack(rig);
  const before = rig.calls("receipt").length;
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(1n), gaps: true },
    })
    .run();
  rig.answer("mail", page([], 1n));
  expect(rig.calls("receipt")).toHaveLength(before);
  expect(rig.state.handledAnswered?.message_id).toBe("m1");
});
