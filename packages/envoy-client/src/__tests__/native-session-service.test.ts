import { describe, expect, test } from "bun:test";
import {
  type CanonicalScope,
  decodeHeartbeatAnswer,
  decodeSessionListAnswer,
  decodeSessionLiveCopy,
  decodeSessionMailAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  type EnvoyPresence,
  encodeHeartbeatRequest,
  encodeRoleRequestAuthority,
  encodeSessionListRequest,
  encodeSessionMailRequest,
  encodeSessionReceiptRequest,
  encodeSessionRefuseRequest,
  type HeartbeatMailRequest,
  ROLE_AUTHORITY_HEADER,
  type SessionListChange,
  type SessionMailPage,
  type SessionPlace,
  type SessionReceiptRequest,
  type SessionRefuseReason,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionServiceReplyPrefix,
  sessionServiceSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import {
  A,
  at,
  B,
  bench,
  C,
  digest,
  HOUR,
  lost,
  numbers,
  Program,
  rightsTo,
  rules,
  SESSION,
  START,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";
import { SessionService } from "../../test/native/session-mail/service";
import type { Delivery, Frame, Verb } from "../../test/native/session-mail/types";

describe("the situations of the calls", () => {
  test("a start: the presence stands, a list is stored over none, and the first page is at 0", async () => {
    const { service, program, pass } = bench();
    expect(await program.beat()).toEqual({
      presence: "stands",
      mail: {
        state: "known",
        mailbox_id: "mailbox-1",
        log_id: "log-1",
        list_seq: null,
        newest: new Map([[SESSION, 0n]]),
        taken_off: new Map(),
        gaps: false,
        given_again: false,
        replaces_wanted: false,
      },
    });
    await pass(40);
    expect(await program.list({ new_session: true })).toEqual({ status: "no_list" });
    expect(await program.list({ whole: true, new_session: true, add: [A] })).toEqual({
      status: "stored",
      list: {
        log_id: "log-1",
        list_seq: 1n,
        list_id: "list-1",
        topics: [A],
        leaves_out: [],
        taken_off: new Map(),
      },
      added: [],
      refused: [],
    });
    expect(await program.mail()).toEqual({
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      through: new Map([[SESSION, at(0, 0)]]),
      more: false,
      gaps: [],
      given_again: [],
      copies: [],
    });
    expect(service.asked.map((call) => [call.verb, call.at - START])).toEqual([
      ["heartbeat", 0],
      ["list", 40],
      ["list", 40],
      ["mail", 40],
    ]);
    expect(service.broken).toEqual([]);
  });

  test("a lost live copy shows in the next one's `before`, and the last one in a heartbeat", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    await program.page();
    service.planLive(program.connection, "lost");
    store(1);
    store(2);
    await pass(0);
    expect(program.live()).toMatchObject([{ seq: 2n, before: 1n, log_seq: 3n, list_seq: 1n }]);
    expect(numbers(await program.page({ after: 0, reach: 2 }))).toEqual([1, 2]);
    service.planLive(program.connection, "lost");
    store(3);
    await pass(0);
    expect(program.live()).toHaveLength(1);
    expect((await program.known()).newest).toEqual(new Map([[SESSION, 3n]]));
  });

  test("a crash with three copies open: the next program reads them all from the place", async () => {
    const { service, clock, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    for (const n of [1, 2, 3, 4]) store(n);
    await program.page();
    service.hostHandled(SESSION, digest(1));
    expect(await program.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
    service.disconnect(program.connection);
    const next = new Program(service, clock, "program-2");
    await next.stored({ base: { log_id, list_seq } });
    expect(numbers(await next.page())).toEqual([2, 3, 4]);
    expect(service.left(SESSION)).toEqual([2n, 3n, 4n]);
  });

  test("restored mailboxes: every numbered call hears the new store, and the page has the gap", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    const earlier = service.moment();
    store(2);
    await program.page();
    service.restore({ mailboxes: earlier.mailboxes }, { mailboxes: "mailbox-2" });
    const other = { code: "other_mailbox", mailbox_id: "mailbox-2" };
    expect(await program.mail({ after: 2 })).toEqual(other);
    expect(await program.receipt({ place: at(2, 3) })).toEqual(other);
    expect(await program.refuse(2)).toEqual(other);
    expect(await program.known()).toMatchObject({
      mailbox_id: "mailbox-2",
      newest: new Map([[SESSION, 1n]]),
      gaps: true,
    });
    expect(await program.page()).toMatchObject({
      mailbox_id: "mailbox-2",
      gaps: [lost(0, undefined, "mailbox-2")],
      copies: [{ seq: 1n }],
    });
  });

  test("two programs read the same page, and the second one's receipt is a success", async () => {
    const { service, clock, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    const other = new Program(service, clock, "program-2");
    await other.stored({ base: { log_id, list_seq } });
    expect(numbers(await program.page())).toEqual([1]);
    expect(numbers(await other.page())).toEqual([1]);
    service.hostHandled(SESSION, digest(1));
    expect(await program.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
    expect(await other.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
    expect(service.broken).toEqual([]);
  });
});

describe("what holds for every call", () => {
  test("an answer comes under the session's own prefix with the id of its request", async () => {
    const { program } = bench();
    const body = program.mailBody();
    const { request_id } = JSON.parse(body);
    const answer = decodeSessionMailAnswer(await program.ask("mail", body));
    expect(answer.request_id).toBe(request_id);
    expect(program.frames[0]?.subject).toBe(
      `${sessionServiceReplyPrefix(SESSION, program.context)}.${request_id}`
    );
  });

  test("rights that are missing, twice there or another context's: a minute, and nothing changes", async () => {
    const { service, program } = bench();
    const { log_id, list_seq } = await program.signIn();
    const own = encodeRoleRequestAuthority({ scope: program.rights });
    const others = encodeRoleRequestAuthority({ scope: rightsTo("OTHER") });
    for (const values of [[], [own, own], [others], ["{"]]) {
      const body = program.listBody({ start: false, base: { log_id, list_seq }, add: [B] });
      const headers = values.map((value) => [ROLE_AUTHORITY_HEADER, value] as const);
      expect(decodeSessionListAnswer(await program.ask("list", body, { headers }))).toMatchObject({
        refusal: { code: "unavailable", retry_after_ms: 60_000 },
      });
    }
    expect(service.list(SESSION)?.topics).toEqual([A]);
    expect(rules(service).filter((rule) => rule === "authority")).toHaveLength(4);
  });

  test("a body that is no request of its verb is a bad request, and one without an id has no answer", async () => {
    const { service, program, pass } = bench();
    const request_id = program.id();
    const body = JSON.stringify({ request_id });
    const refusal = { request_id, refusal: { code: "bad_request" } };
    expect(decodeSessionListAnswer(await program.ask("list", body))).toEqual(refusal);
    expect(decodeSessionMailAnswer(await program.ask("mail", body))).toEqual(refusal);
    expect(decodeSessionReceiptAnswer(await program.ask("receipt", body))).toEqual(refusal);
    expect(decodeSessionRefuseAnswer(await program.ask("refuse", body))).toEqual(refusal);
    expect(decodeHeartbeatAnswer(await program.ask("heartbeat", body))).toEqual(refusal);
    program.send("mail", "{}");
    await pass(0);
    expect(program.answers()).toHaveLength(5);
    expect(new Set(rules(service))).toEqual(new Set(["malformed"]));
  });

  test("a call on another session's subject goes nowhere", async () => {
    const { service, program, pass } = bench();
    const subject = sessionServiceSubject("mail", "another-session", program.context);
    program.send("mail", program.mailBody(), { subject });
    await pass(0);
    expect(service.asked).toEqual([]);
    expect(rules(service)).toEqual(["subject"]);
  });

  test("while the service answers `unavailable`, only the heartbeat gets through", async () => {
    const { service, program } = bench();
    await program.signIn();
    service.settings.unavailable = 7_000;
    expect(await program.mail()).toEqual({ code: "unavailable", retry_after_ms: 7_000 });
    expect(await program.beat()).toMatchObject({ presence: "stands", mail: { state: "known" } });
  });
});

describe("the heartbeat with mail", () => {
  test("no mail part is asked for, so none is answered", async () => {
    const { program } = bench();
    const body = encodeHeartbeatRequest({ request_id: program.id(), presence: program.presence });
    expect(decodeHeartbeatAnswer(await program.ask("heartbeat", body))).toMatchObject({
      result: { presence: "stands" },
    });
    expect(
      program.answers()[0] && new TextDecoder().decode(program.answers()[0]?.body)
    ).not.toContain("mail");
  });

  test("a mail part that cannot be read leaves the presence standing and is not kept", async () => {
    const { service, program } = bench();
    const good = { mailbox_id: "mailbox-1", at_host: new Map([[SESSION, 4n]]) };
    await program.beat(good);
    const bad = JSON.stringify({
      request_id: program.id(),
      presence: { ...program.presence, title: "renamed" },
      mail: { mailbox_id: "mailbox-1", at_host: { [SESSION]: "5" } },
    });
    expect(decodeHeartbeatAnswer(await program.ask("heartbeat", bad))).toMatchObject({
      result: { presence: "stands", mail: { state: "unknown", retry_after_ms: 60_000 } },
    });
    expect(service.presences(SESSION)["program-1"]).toMatchObject({
      presence: { title: "renamed" },
    });
    expect(service.presences(SESSION)["program-1"]?.mail).toBeUndefined();
  });

  test("the end of one program's presence leaves the other one's and the list", async () => {
    const { service, clock, program } = bench();
    await program.signIn();
    await new Program(service, clock, "program-2").beat();
    const body = encodeHeartbeatRequest({ request_id: program.id(), end: "program-1" });
    expect(decodeHeartbeatAnswer(await program.ask("heartbeat", body))).toMatchObject({
      result: { presence: "ended" },
    });
    expect(Object.keys(service.presences(SESSION))).toEqual(["program-2"]);
    expect(service.list(SESSION)?.topics).toEqual([A]);
  });

  test("a closed topic is taken off first and named until the host has saved it, also when open again", async () => {
    const { service, program } = bench();
    await program.signIn([A, B]);
    service.topic(A, { refused: "private_project" });
    service.plan("heartbeat", { answer: { mailUnknown: 2_000 } });
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 2_000 });
    const taken = new Map([["private_project", [A]]]);
    expect(await program.known()).toMatchObject({ list_seq: 2n, taken_off: taken });
    service.topic(A);
    expect(await program.known()).toMatchObject({ list_seq: 2n, taken_off: taken });
    const base = { log_id: "log-1", list_seq: 2n };
    const { list } = await program.stored({ start: false, base, saved: [A] });
    expect(list).toMatchObject({ topics: [B], taken_off: new Map() });
  });

  test("a topic that cannot be judged now stays followed", async () => {
    const { service, program } = bench();
    await program.signIn();
    service.topic(A, { later: 5_000 });
    expect(await program.known()).toMatchObject({ list_seq: 1n, taken_off: new Map() });
  });
});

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
