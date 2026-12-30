import { describe, expect, test } from "bun:test";
import { decodeSessionListAnswer } from "@legion/contracts/envoy-native";
import {
  A,
  B,
  bench,
  C,
  numbers,
  Program,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";

describe("faults by call", () => {
  const cases = [
    { name: "a lost request", fault: { request: "lost" }, arrives: [], answered: [] },
    { name: "a late request", fault: { request: { lateBy: 40 } }, arrives: [40], answered: [40] },
    {
      name: "a request twice",
      fault: { request: { twiceBy: 40 } },
      arrives: [0, 40],
      answered: [0, 40],
    },
    { name: "a lost answer", fault: { answer: "lost" }, arrives: [0], answered: [] },
    { name: "a late answer", fault: { answer: { lateBy: 40 } }, arrives: [0], answered: [40] },
  ] as const;
  for (const { name, fault, arrives, answered } of cases) {
    test(`${name}: what arrives works, and only what is answered is heard`, async () => {
      const { service, program, pass } = bench();
      const { log_id, list_seq } = await program.signIn();
      service.plan("list", fault);
      program.send(
        "list",
        program.listBody({ start: false, base: { log_id, list_seq }, add: [B] })
      );
      await pass(39);
      const isEarly = arrives.some((ms) => ms === 0);
      expect(service.list(SESSION)?.topics).toEqual(isEarly ? [A, B] : [A]);
      await pass(1);
      const call = service.asked.at(-1);
      expect(call?.arrivals.map((time) => time - START)).toEqual([...arrives]);
      expect(call?.answers.map((answer) => answer.at - START)).toEqual([...answered]);
      expect(service.list(SESSION)?.topics).toEqual(name === "a lost request" ? [A] : [A, B]);
    });
  }

  test("a late request works on the state at its arrival", async () => {
    const { service, clock, program, pass } = bench();
    const { log_id, list_seq } = await program.signIn();
    service.plan("list", { request: { lateBy: 40 } });
    program.send("list", program.listBody({ start: false, base: { log_id, list_seq }, add: [B] }));
    const other = new Program(service, clock, "program-2");
    await other.stored({ base: { log_id, list_seq }, add: [C] });
    await pass(40);
    const late = program.answers().at(-1);
    expect(late && decodeSessionListAnswer(late.body)).toMatchObject({
      result: { status: "changed", list: { topics: [A, C] } },
    });
  });

  test("`unavailable`, `bad_request` and an unknown code do nothing, and garbled bytes hide what was done", async () => {
    const { service, program } = bench();
    const { log_id, list_seq } = await program.signIn();
    const change = { start: false, base: { log_id, list_seq }, add: [B] };
    service.plan(
      "list",
      { answer: { tryAgain: 10 } },
      { answer: "bad_request" },
      { answer: { unknownCode: "a_later_code" } },
      { answer: { raw: '{"request_id":"$request_id","result":{"status":"stored"}}' } }
    );
    expect(await program.list(change)).toEqual({ code: "unavailable", retry_after_ms: 10 });
    expect(await program.list(change)).toEqual({ code: "bad_request" });
    expect(await program.list(change)).toEqual({ code: "a_later_code" });
    expect(service.list(SESSION)?.topics).toEqual([A]);
    expect(program.list(change)).rejects.toThrow("list");
    await program.clock.runUntil(program.clock.now());
    expect(service.list(SESSION)?.topics).toEqual([A, B]);
  });

  test("a garbled answer to a refusal stops neither the clock nor the later calls", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    await program.page();
    service.plan("refuse", { answer: { raw: "no JSON" } });
    await program.ask("refuse", program.refuseBody(1, { kind: "unreadable" }));
    expect(await program.refuse(1)).toBe("refused");
    expect(service.notices).toHaveLength(1);
  });

  test("a service that is away hears nothing, and live copies go on", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    service.settings.isAway = true;
    program.send("mail", program.mailBody());
    store(1);
    await pass(60_000);
    expect(program.answers()).toHaveLength(2);
    expect(program.live()).toMatchObject([{ seq: 1n }]);
    service.settings.isAway = false;
    expect(numbers(await program.page())).toEqual([1]);
  });
});
