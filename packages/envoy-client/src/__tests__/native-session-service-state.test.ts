import { describe, expect, test } from "bun:test";
import {
  decodeSessionMailAnswer,
  type EnvoyPresence,
  encodeHeartbeatRequest,
  encodeRoleRequestAuthority,
  encodeSessionMailRequest,
  ROLE_AUTHORITY_HEADER,
  sessionServiceSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import {
  A,
  B,
  bench,
  C,
  digest,
  Program,
  rightsTo,
  rules,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";
import { SessionService } from "../../test/native/session-mail/service";

describe("a copy of the stand-in", () => {
  test("a copy goes its own way from a request that is still under way", async () => {
    const { service, clock, program, pass } = bench();
    const { log_id, list_seq } = await program.signIn();
    service.plan("list", { request: { lateBy: 50 } });
    program.send("list", program.listBody({ start: false, base: { log_id, list_seq }, add: [B] }));
    await pass(20);
    const clock2 = new Timeline(clock.now());
    const copy = service.clone(clock2);
    expect(copy.text()).toBe(service.text());
    const other = new Program(service, clock, "program-2");
    await other.stored({ base: { log_id, list_seq }, add: [C] });
    await pass(30);
    await clock2.runUntil(clock.now());
    expect(service.list(SESSION)?.topics).toEqual([A, C]);
    expect(copy.list(SESSION)?.topics).toEqual([A, B]);
    expect(copy.drain().map(({ connection }) => connection)).toEqual([program.connection]);
    expect(copy.text()).not.toBe(service.text());
  });

  test("two ways to one state have one text, whatever was asked on the way", async () => {
    const one = bench();
    await one.program.signIn();
    await one.program.beat();
    await one.program.page();
    const two = bench();
    await two.program.signIn();
    await two.program.beat();
    await two.program.page();
    await two.program.page();
    await two.program.beat();
    expect(two.service.text()).toBe(one.service.text());
    two.store(1);
    expect(two.service.text()).not.toBe(one.service.text());
  });

  test("a heartbeat before the sign-in leaves nothing in the text", async () => {
    const one = bench();
    await one.program.signIn();
    await one.program.beat();
    const two = bench();
    await two.program.beat();
    await two.program.signIn();
    await two.program.beat();
    expect(two.service.text()).toBe(one.service.text());
  });
});
describe("exact wire limits and state identity", () => {
  test("two requests due at different times cannot have the same state text", async () => {
    const { service, clock, program } = bench();
    const base = await program.signIn();
    service.plan("list", { request: { lateBy: 50 } });
    program.send("list", program.listBody({ start: false, base, add: [B] }));
    const state = service.snapshot();
    const pending = state.pending[0];
    if (pending?.kind !== "request") throw new Error("no queued request");
    state.pending[0] = { ...pending, at: pending.at + 1 };
    const other = new SessionService(new Timeline(clock.now()), state);
    expect(other.text()).not.toBe(service.text());
  });

  test("a message at a different age cannot have the same state text", async () => {
    const { service, clock, program, store } = bench();
    await program.signIn();
    store(1);
    const other = service.clone(new Timeline(clock.now() + 1));
    expect(other.text()).not.toBe(service.text());
  });

  test("a maximum-length project does not make a one-copy page exceed the NATS limit", async () => {
    const { service, program } = bench();
    await program.signIn();
    const project = "ABCDEFGHIJ";
    service.store(SESSION, { id: digest(1), body: "x".repeat(999_998), project });
    const wider = new Program(service, program.clock, "program-2", rightsTo(project));
    await wider.stored({ base: { log_id: "log-1", list_seq: 1n } });
    const answer = await wider.ask("mail", wider.mailBody());
    expect(answer.length).toBeLessThanOrEqual(1_048_576);
    expect(decodeSessionMailAnswer(answer)).toMatchObject({ result: { copies: [{ seq: 1n }] } });
  });
});
describe("review: a copy of the stand-in", () => {
  test("two states whose queued request belongs to different connections have different texts", async () => {
    const { service, clock, program } = bench();
    const first = await program.signIn();
    const other = new Program(service, clock, "program-2");
    await other.stored({ base: first });
    const state = service.snapshot();
    const send = (to: SessionService, from: Program, request_id: string) =>
      to.send(from.connection, {
        subject: sessionServiceSubject("mail", SESSION, from.context),
        headers: [[ROLE_AUTHORITY_HEADER, encodeRoleRequestAuthority({ scope: from.rights })]],
        body: new TextEncoder().encode(encodeSessionMailRequest({ request_id, after: new Map() })),
      });
    const one = new SessionService(new Timeline(START), state);
    const two = new SessionService(new Timeline(START), state);
    for (const each of [one, two])
      each.plan("mail", { request: { lateBy: 500 } }, { request: "lost" });
    send(one, program, "a".repeat(32));
    send(one, other, "b".repeat(32));
    send(two, other, "a".repeat(32));
    send(two, program, "b".repeat(32));
    const normalize = (source: SessionService) => {
      const state = source.snapshot();
      for (const connection of Object.values(state.connections))
        connection.outstanding = { mail: { 0: START } };
      return new SessionService(new Timeline(START), state);
    };
    expect(normalize(one).text()).not.toBe(normalize(two).text());
  });

  test("two states whose late answer belongs to different open calls have different texts", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    const body = program.mailBody();
    service.plan("mail", { answer: { lateBy: 10_000 } }, { request: "lost" });
    program.send("mail", body);
    await pass(6_000);
    program.send("mail", body);
    const state = service.snapshot();
    const pending = state.pending[0];
    if (pending?.kind !== "delivery" || pending.call === undefined)
      throw new Error("no pending answer");
    state.pending[0] = { ...pending, call: pending.call + 1 };
    const clock = new Timeline(START + 6_000);
    const other = new SessionService(clock, state);
    expect(other.text()).not.toBe(service.text());
    await pass(4_000);
    await clock.runUntil(START + 10_000);
    program.send("mail", program.mailBody());
    const last = service.asked.at(-1);
    if (last === undefined) throw new Error("no last call");
    other.send(program.connection, last.request);
    expect(rules(service)).toEqual(["one_at_a_time"]);
    expect(rules(other)).toEqual([]);
  });

  test("a queued refusal's captured message is part of the text of a state", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    await program.page();
    service.plan("refuse", { request: { lateBy: 20 } });
    program.send("refuse", program.refuseBody(1, { kind: "host_refused" }));
    const state = service.snapshot();
    const pending = state.pending[0];
    if (pending?.kind !== "request") throw new Error("no queued refusal");
    const call = state.asked[pending.call];
    if (call?.refusal === undefined) throw new Error("no captured refusal");
    call.refusal = { ...call.refusal, message_id: digest(999) };
    const clock = new Timeline(START);
    const other = new SessionService(clock, state);
    expect(other.text()).not.toBe(service.text());
    await pass(20);
    await clock.runUntil(START + 20);
    expect(service.snapshot().programs.get(`${SESSION}/${program.name}`)?.refused).toEqual([
      digest(1),
    ]);
    expect(other.snapshot().programs.get(`${SESSION}/${program.name}`)?.refused).toEqual([
      digest(999),
    ]);
  });

  test("a session named __proto__ keeps its state to itself", async () => {
    const clock = new Timeline(START);
    const service = new SessionService(clock);
    const session = "__proto__";
    const name = "a-program-of-proto";
    const rights = rightsTo("ACME");
    const connection = service.connect({ session, program: name, rights });
    const presence: EnvoyPresence = {
      protocol: 1,
      session_id: session,
      client_instance_id: name,
      instance_missing: false,
      plugin: "test",
      plugin_version: "1",
      machine_id: "machine",
      host: "host",
      dir: "/work",
      title: "session",
      capabilities: [],
    };
    const request = encodeHeartbeatRequest({ request_id: "a".repeat(32), presence });
    try {
      service.send(connection, {
        subject: sessionServiceSubject("heartbeat", session, tokenAnswerContextId(rights, session)),
        headers: [],
        body: new TextEncoder().encode(request),
      });
      await clock.runUntil(clock.now());
      expect(Object.hasOwn(Object.prototype, name)).toBe(false);
      expect(Object.keys(service.presences(session))).toEqual([name]);
    } finally {
      Reflect.deleteProperty(Object.prototype, name);
    }
  });
});
