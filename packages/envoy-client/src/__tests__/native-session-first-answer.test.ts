import { describe, expect, test } from "bun:test";
import { agentInputSubject, type SessionMailCopy } from "@legion/contracts/envoy-native";
import {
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
  session,
  textOf,
  under,
} from "../../test/native/session-bench";
import {
  heartbeatFence,
  openCalls,
  type SessionAnswer,
  type SessionEvent,
} from "../native/session";

for (const first of ["page", "unavailable"] as const) {
  test(`RD10.${first === "page" ? "2" : "3"}: the first ${first} answer alone controls its request`, () => {
    const rig = idle();
    rig
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(300n) })
      .run();
    const request = rig.last("mail");
    expect(request.request).toEqual(
      expect.objectContaining({
        request: expect.objectContaining({ after: new Map([[session, 0n]]), reach: 300n }),
      })
    );
    const success = { request_id: "same", result: page([copy(1)], 1n, { more: true }) };
    const refusal = {
      request_id: "same",
      refusal: { code: "unavailable", retry_after_ms: 3000 },
    } as const;
    rig
      .event({ kind: "answer", call: request.call, answer: first === "page" ? success : refusal })
      .run();
    const state = textOf(rig.state);
    const count = rig.acts.length;
    rig
      .event({ kind: "answer", call: request.call, answer: first === "page" ? refusal : success })
      .run();
    expect(textOf(rig.state)).toBe(state);
    expect(rig.acts).toHaveLength(count);
    expect(messages(rig)).toEqual(first === "page" ? ["m1"] : []);
    if (first === "unavailable") {
      rig.advance(2999);
      expect(rig.calls("mail")).toHaveLength(2);
      rig.advance(3000);
      expect(rig.last("mail").call).toBeGreaterThan(request.call);
      rig.answer("mail", page([copy(1)]));
      expect(messages(rig)).toEqual(["m1"]);
    }
  });
}

for (const refusal of ["unavailable", "bad_request", "malformed"] as const) {
  test(`a list try ending with ${refusal} leaves an older definite try eligible`, () => {
    const rig = idle();
    saveAll(rig);
    rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
    const older = rig.last("list");
    rig.advance(10_000);
    const newer = rig.last("list");
    const event: SessionEvent =
      refusal === "malformed"
        ? { kind: "malformed", call: newer.call }
        : {
            kind: "answer",
            call: newer.call,
            answer: {
              request_id: "newer",
              refusal:
                refusal === "unavailable"
                  ? { code: refusal, retry_after_ms: 30000 }
                  : { code: refusal },
            },
          };
    rig.event(event).run();
    expect(openCalls(rig.state).has(newer.call)).toBe(false);
    expect(openCalls(rig.state).has(older.call)).toBe(true);
    rig
      .event({
        kind: "answer",
        call: older.call,
        answer: {
          request_id: "older",
          result: {
            status: "stored",
            list: { ...list, list_seq: 2n, topics: ["A"] },
            added: [],
            refused: [],
          },
        },
      })
      .run();
    expect(openCalls(rig.state).has(older.call)).toBe(false);
    expect(rig.state.follows.base?.list_seq).toBe(2n);
    expect(rig.state.follows.news.flatMap(({ news }) => news.answered)).toEqual(["a"]);
    if (refusal === "unavailable") {
      rig.event({ kind: "changes", changes: [{ id: "b", topic: "B", kind: "follow" }] }).run();
      const count = rig.calls("list").length;
      rig.advance(39_999);
      expect(rig.calls("list")).toHaveLength(count);
      rig.advance(40_000);
      expect(rig.calls("list")).toHaveLength(count + 1);
    }
  });
}

for (const verb of ["list", "mail"] as const)
  test.each([
    { named: 1_000, pauses: 3, what: "leaves the pause of the newer try as it is" },
    { named: 60_000, pauses: 1, what: "holds back the try after the newer one" },
  ])(
    `rule 11: a wait of $named ms that an older try of the same ${verb} hears $what`,
    ({ named, pauses }) => {
      const pause = verb === "list" ? 10_000 : 5_000;
      const next = pauses * pause + (pauses === 1 ? named : 0);
      const rig = idle();
      saveAll(rig);
      rig
        .event(
          verb === "list"
            ? { kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }
            : { kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) }
        )
        .run();
      const { call } = rig.last(verb);
      expect(rig.advance(pause).last(verb).call).toBeGreaterThan(call);
      const refusal = { code: "unavailable", retry_after_ms: named } as const;
      rig.event({ kind: "answer", call, answer: { request_id: "older", refusal } }).run();
      const tries = rig.calls(verb).length;
      rig.advance(next - 1);
      expect(rig.calls(verb)).toHaveLength(tries);
      rig.advance(next);
      expect(rig.calls(verb)).toHaveLength(tries + 1);
    }
  );

for (const verb of ["list", "mail"] as const) {
  const pause = verb === "list" ? 10_000 : 5_000;
  const asks = (rig: Rig, seq: number): SessionEvent =>
    verb === "list"
      ? { kind: "changes", changes: [{ id: `c${seq}`, topic: `T${seq}`, kind: "follow" }] }
      : { kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(BigInt(seq)) };
  const refused = (rig: Rig, call: number, named: number): Rig => {
    const refusal = { code: "unavailable", retry_after_ms: named } as const;
    return rig.event({ kind: "answer", call, answer: { request_id: `${call}`, refusal } }).run();
  };
  const twoTries = (named: number): Rig => {
    const rig = idle();
    saveAll(rig);
    rig.event(asks(rig, 1)).run();
    const { call } = rig.last(verb);
    expect(rig.advance(pause).last(verb).call).toBeGreaterThan(call);
    return refused(rig, call, named);
  };
  const expectNext = (rig: Rig, at: number): void => {
    const tries = rig.calls(verb).length;
    rig.advance(at - 1);
    expect(rig.calls(verb)).toHaveLength(tries);
    rig.advance(at);
    expect(rig.calls(verb)).toHaveLength(tries + 1);
  };

  test(`rule 11: a shorter wait that an older try of the same ${verb} hears holds after a new connection`, () => {
    expectNext(reconnect(twoTries(3_000)), pause + 3_000);
  });

  test(`rule 11: so it does after the answer to the newer try of the ${verb}, and the newer try's pause is over`, () => {
    const rig = twoTries(3_000);
    if (verb === "mail") rig.answer("mail", page([copy(1)]));
    else rig.answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics: ["T1"] } });
    saveAll(rig);
    rig.event(asks(rig, 2)).run();
    expectNext(rig, pause + 3_000);
  });

  test.each([1_000, 60_000])(
    `rule 11: a wait of %i ms that an older try of the ${verb} hears frees no call that rests after bad_request`,
    (named) => {
      const rig = idle();
      saveAll(rig);
      rig.event(asks(rig, 1)).run();
      const { call } = rig.last(verb);
      const newer = rig.advance(pause).last(verb).call;
      expect(newer).toBeGreaterThan(call);
      const refusal = { code: "bad_request" } as const;
      rig.event({ kind: "answer", call: newer, answer: { request_id: "newer", refusal } }).run();
      refused(rig, call, named);
      const tries = rig.calls(verb).length;
      rig.advance(80_000);
      expect(rig.calls(verb)).toHaveLength(tries);
      rig.event({ kind: "beat" }).run();
      expect(rig.calls(verb)).toHaveLength(tries + 1);
    }
  );

  test(`rule 11: a shorter wait that the newer try of the ${verb} hears takes nothing off the longer one`, () => {
    const rig = twoTries(60_000);
    expectNext(refused(rig, rig.last(verb).call, 1_000), pause + 60_000);
  });
}

test("a definite size refusal retires all tries without settling a later wish", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  const older = rig.last("list");
  rig.event({ kind: "changes", changes: [{ id: "b", topic: "B", kind: "follow" }] });
  rig.advance(10_000);
  const newer = rig.last("list");
  expect(newer.call).toBeGreaterThan(older.call);
  rig
    .event({
      kind: "answer",
      call: older.call,
      answer: { request_id: "older", refusal: { code: "list_too_large" } },
    })
    .run();
  expect(openCalls(rig.state).has(newer.call)).toBe(false);
  expect(rig.state.follows.news.flatMap(({ news }) => news.answered)).toEqual(["a"]);
  expect(rig.last("list").request).toMatchObject({ request: { add: ["B"] } });
});

test("rule 14: the end names the newest list that the service has stored, also one of a start that another one has overtaken", () => {
  const rig = idle();
  const beat = (word: Partial<ReturnType<typeof known>>) => {
    const mail = { ...known(), ...word };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    return rig.last("list");
  };
  const older = beat({ replaces_wanted: true });
  expect(older.request).toMatchObject({ request: { start: true } });
  beat({ log_id: "l2" });
  rig.advance(10_000);
  expect(rig.last("list").call).toBeGreaterThan(older.call);
  rig.answer("list", { status: "no_list" });
  const stored = { ...STORED, list: { ...list, log_id: "l2", list_id: "stored" } };
  const answer = { request_id: "older", result: stored };
  rig.event({ kind: "answer", call: older.call, answer }).run();
  rig.event({ kind: "end", withinMs: 1_000 }).run();
  expect(rig.last("list").request).toMatchObject({ request: { end: true, list_id: "stored" } });
});

test("rule 14: a list that a start has overtaken says nothing once that start is answered, also of the list that the end names", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  const older = rig.last("list");
  expect(older.request).toMatchObject({ request: { start: false, add: ["A"] } });
  const mail = { ...known(), log_id: "l2" };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.advance(10_000);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", { status: "no_list" });
  const before = textOf(rig.state);
  const late = { ...STORED, list: { ...list, list_seq: 2n, list_id: "late", topics: ["A"] } };
  const answer = { request_id: "older", result: late };
  rig.event({ kind: "answer", call: older.call, answer }).run();
  expect(textOf(rig.state)).toBe(before);
  rig.event({ kind: "end", withinMs: 1_000 }).run();
  expect(rig.last("list").request).toMatchObject({ request: { end: true, list_id: "list1" } });
});

test("rule 11: the pause of a list that was overtaken twice cuts no longer wait that the service has named", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  const other = (seq: bigint) => ({
    status: "changed",
    context_id: under.context_id,
    list: { ...list, list_seq: seq },
  });
  rig.answer("list", other(2n));
  saveAll(rig);
  const older = rig.last("list");
  const newer = rig.advance(10_000).last("list");
  expect(newer.call).toBeGreaterThan(older.call);
  const refusal = { code: "unavailable", retry_after_ms: 60_000 } as const;
  const wait = { request_id: "newer", refusal };
  rig.event({ kind: "answer", call: newer.call, answer: wait }).run();
  const answer = { request_id: "older", result: other(3n) } as SessionAnswer;
  rig.event({ kind: "answer", call: older.call, answer }).run();
  saveAll(rig);
  const tries = rig.calls("list").length;
  rig.advance(69_999);
  expect(rig.calls("list")).toHaveLength(tries);
  rig.advance(70_000);
  expect(rig.calls("list")).toHaveLength(tries + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { base: { list_seq: 3n }, add: ["A"] },
  });
});

test("a second answer to a list says nothing, also of the list that the end names", () => {
  const rig = new Rig().event({ kind: "up" }).run();
  const { call } = rig.last("list");
  rig.answer("list", STORED);
  const before = textOf(rig.state);
  const again = { ...STORED, list: { ...list, list_id: "second" } };
  rig.event({ kind: "answer", call, answer: { request_id: "again", result: again } }).run();
  expect(textOf(rig.state)).toBe(before);
});

test("rule 11: a list that is too long lets the sign-in that has replaced it go at once", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  const older = rig.last("list");
  const mail = { ...known(), log_id: "l2" };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  expect(rig.last("list").call).toBe(older.call);
  rig
    .event({
      kind: "answer",
      call: older.call,
      answer: { request_id: "older", refusal: { code: "list_too_large" } },
    })
    .run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  expect(rig.state.follows.news).toEqual([]);
});

test("RD10.2: a second answer to an answered read does not hold back the read that follows it", () => {
  const rig = idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(2n) })
    .run();
  const { call } = rig.last("mail");
  rig.answer("mail", page([copy(1)], 1n, { more: true }));
  const next = rig.last("mail");
  expect(next.call).toBeGreaterThan(call);
  const state = textOf(rig.state);
  rig
    .event({
      kind: "answer",
      call,
      answer: { request_id: "same", refusal: { code: "unavailable", retry_after_ms: 3000 } },
    })
    .run();
  expect(textOf(rig.state)).toBe(state);
  rig.answer("mail", page([copy(2)], 2n));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

describe("the first answer to a call counts, and a different one after it changes nothing", () => {
  const unavailable = { refusal: { code: "unavailable", retry_after_ms: 60_000 } };
  const later = { ...list, list_seq: 2n, topics: ["A"] };
  const places = (seq: bigint, mailbox_id = "m1") => ({
    result: {
      mailbox_id,
      log_id: "l1",
      places: new Map([[session, { seq, log_seq: seq * 10n, log_id: "l1" }]]),
    },
  });
  const bad = copy(1, { origin_subject: agentInputSubject("acme", "another", "instruction") });
  const reads = (...copies: readonly SessionMailCopy[]): Rig =>
    idle()
      .event({ kind: "heartbeat", fence: heartbeatFence(idle().state, 0), mail: known(1n) })
      .run()
      .answer("mail", page(copies));
  type Answer =
    | Pick<Extract<SessionAnswer, { readonly refusal: object }>, "refusal">
    | Pick<Extract<SessionAnswer, { readonly result: object }>, "result">;
  const calls: readonly {
    readonly verb: "list" | "mail" | "receipt" | "refuse";
    readonly asks: () => Rig;
    readonly answers: Readonly<Record<string, Answer>>;
  }[] = [
    {
      verb: "list",
      asks: () => {
        const rig = idle();
        saveAll(rig);
        return rig
          .event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] })
          .run();
      },
      answers: {
        stored: { result: { status: "stored", list: later, added: [], refused: [] } },
        changed: { result: { status: "changed", context_id: "c", list: { ...later, topics: [] } } },
        no_list: { result: { status: "no_list", last_write: null } },
        list_too_large: { refusal: { code: "list_too_large" } },
        unavailable,
      },
    },
    {
      verb: "mail",
      asks: () =>
        idle()
          .event({ kind: "heartbeat", fence: heartbeatFence(idle().state, 0), mail: known(2n) })
          .run(),
      answers: {
        "a page": { result: page([copy(1), copy(2)]) },
        "a page of another mailbox": { result: page([], 0n, { mailbox_id: "m2" }) },
        no_list: { refusal: { code: "no_list" } },
        unavailable,
      },
    },
    {
      verb: "receipt",
      asks: () => reads(copy(1)).word("m1", "handled"),
      answers: {
        "its place": places(1n),
        "a lower place": places(0n),
        "a place in another mailbox": places(1n, "m2"),
        unavailable,
      },
    },
    {
      verb: "refuse",
      asks: () => reads(bad),
      answers: {
        refused: { result: { status: "refused" } },
        not_here: { result: { status: "not_here" } },
        other_mailbox: { refusal: { code: "other_mailbox", mailbox_id: "m2" } },
        unavailable,
      },
    },
  ];
  for (const { verb, asks, answers } of calls)
    for (const [first, one] of Object.entries(answers))
      for (const [second, other] of Object.entries(answers).filter(([name]) => name !== first))
        test(`${verb}: ${first}, then ${second}`, () => {
          const rig = asks();
          const { call } = rig.last(verb);
          const hears = (answer: Answer) =>
            rig.event({ kind: "answer", call, answer: { request_id: "same", ...answer } }).run();
          const before = textOf(rig.state);
          hears(one);
          const after = textOf(rig.state);
          expect(after).not.toBe(before);
          const acts = rig.acts.length;
          hears(other);
          expect(textOf(rig.state)).toBe(after);
          expect(rig.acts).toHaveLength(acts);
        });
});
