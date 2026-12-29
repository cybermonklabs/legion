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
import { SessionService } from "../../test/native/session-mail/service";
import type { Delivery, Frame, Verb } from "../../test/native/session-mail/types";

const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
const START = 1_800_000_000_000;
const HOUR = 3_600_000;
const A = "notifications.dispatch.ACME-1.>";
const B = "notifications.dispatch.ACME-2.>";
const C = "notifications.dispatch.ACME-3.>";
const TRY_AGAIN = { code: "unavailable", retry_after_ms: 1_000 };

const digest = (n: number) => n.toString(16).padStart(64, "0");
const at = (seq: number, log_seq: number, log_id = "log-1"): SessionPlace => ({
  seq: BigInt(seq),
  log_id,
  log_seq: BigInt(log_seq),
});
const lost = (since: number, last?: number, mailbox_id = "mailbox-1") => ({
  kind: "lost",
  session: SESSION,
  mailbox_id,
  since: START + since,
  ...(last === undefined ? {} : { last_lost: BigInt(last) }),
});

function rightsTo(...projects: readonly string[]): CanonicalScope {
  return {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects,
    binding_generation: 0,
    on_behalf_of: "person:someone",
  };
}

class Program {
  static asked = 0;
  readonly frames: Delivery[] = [];
  readonly context: string;
  readonly connection: string;
  readonly presence: EnvoyPresence;

  constructor(
    readonly service: SessionService,
    readonly clock: Timeline,
    readonly name = "program-1",
    readonly rights = rightsTo("ACME")
  ) {
    this.context = tokenAnswerContextId(rights, SESSION);
    this.connection = service.connect({ session: SESSION, program: name, rights }, (frame) =>
      this.frames.push(frame)
    );
    this.presence = {
      protocol: 1,
      session_id: SESSION,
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
  }

  id(): string {
    Program.asked += 1;
    return Program.asked.toString(16).padStart(32, "0");
  }

  send(verb: Verb, body: string, change: Partial<Frame> = {}): void {
    const authority = encodeRoleRequestAuthority({ scope: this.rights });
    this.service.send(this.connection, {
      subject: sessionServiceSubject(verb, SESSION, this.context),
      headers: verb === "heartbeat" ? [] : [[ROLE_AUTHORITY_HEADER, authority]],
      body: new TextEncoder().encode(body),
      ...change,
    });
  }

  async ask(verb: Verb, body: string, change?: Partial<Frame>): Promise<Uint8Array> {
    const before = this.answers().length;
    this.send(verb, body, change);
    await this.clock.runUntil(this.clock.now());
    const answer = this.answers()[before];
    if (answer === undefined) throw new Error(`no answer to ${verb}`);
    return answer.body;
  }

  answers(): Delivery[] {
    return this.frames.filter(({ kind }) => kind === "answer");
  }

  live() {
    return this.frames
      .filter(({ kind }) => kind === "live")
      .map(({ headers, body }) => decodeSessionLiveCopy(SESSION, headers, body).copy);
  }

  listBody(change: Partial<SessionListChange> = {}): string {
    const { start = true } = change;
    return encodeSessionListRequest({
      request_id: this.id(),
      start,
      base: null,
      add: [],
      remove: [],
      whole: false,
      saved: [],
      new_session: false,
      ...(start ? { presence: this.presence } : {}),
      ...change,
    });
  }

  async list(change: Partial<SessionListChange> = {}) {
    const answer = decodeSessionListAnswer(await this.ask("list", this.listBody(change)));
    return "result" in answer ? answer.result : answer.refusal;
  }

  async stored(change: Partial<SessionListChange> = {}) {
    const answer = await this.list(change);
    if (!("status" in answer) || answer.status !== "stored") {
      throw new Error(`the list is ${"status" in answer ? answer.status : answer.code}`);
    }
    return answer;
  }

  async signIn(topics: readonly string[] = [A]) {
    await this.list({ new_session: true });
    return (await this.stored({ whole: true, new_session: true, add: topics })).list;
  }

  async end(list_id: string) {
    const body = encodeSessionListRequest({ request_id: this.id(), end: true, list_id });
    const answer = decodeSessionListAnswer(await this.ask("list", body));
    return "result" in answer ? answer.result : answer.refusal;
  }

  mailBody(from: { after?: number; reach?: number; mailbox_id?: string } = {}): string {
    const { after, reach, mailbox_id = "mailbox-1" } = from;
    return encodeSessionMailRequest({
      request_id: this.id(),
      after: new Map(after === undefined ? [] : [[SESSION, BigInt(after)]]),
      ...(reach === undefined ? {} : { reach: BigInt(reach) }),
      ...(after === undefined && reach === undefined ? {} : { mailbox_id }),
    });
  }

  async mail(from?: { after?: number; reach?: number; mailbox_id?: string }) {
    const answer = decodeSessionMailAnswer(await this.ask("mail", this.mailBody(from)));
    return "result" in answer ? answer.result : answer.refusal;
  }

  async page(from?: { after?: number; reach?: number; mailbox_id?: string }) {
    const answer = await this.mail(from);
    if ("code" in answer) throw new Error(`the page is ${answer.code}`);
    return answer;
  }

  receiptBody(change: Partial<SessionReceiptRequest> & { readonly place?: SessionPlace }): string {
    const { place, ...rest } = change;
    return encodeSessionReceiptRequest({
      request_id: this.id(),
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      places: new Map(place === undefined ? [] : [[SESSION, place]]),
      handled: null,
      gaps: [],
      given_again: [],
      ...rest,
    });
  }

  async receipt(change: Partial<SessionReceiptRequest> & { readonly place?: SessionPlace }) {
    const answer = decodeSessionReceiptAnswer(await this.ask("receipt", this.receiptBody(change)));
    return "result" in answer ? answer.result.places.get(SESSION) : answer.refusal;
  }

  refuseBody(seq: number, reason: SessionRefuseReason, mailbox_id = "mailbox-1"): string {
    return encodeSessionRefuseRequest({
      request_id: this.id(),
      mailbox_id,
      session: SESSION,
      seq: BigInt(seq),
      reason,
    });
  }

  async refuse(
    seq: number,
    reason: SessionRefuseReason = { kind: "unreadable" },
    mailbox_id?: string
  ) {
    const body = this.refuseBody(seq, reason, mailbox_id);
    const answer = decodeSessionRefuseAnswer(await this.ask("refuse", body));
    return "result" in answer ? answer.result.status : answer.refusal;
  }

  async beat(mail: HeartbeatMailRequest | undefined = {}) {
    const body = encodeHeartbeatRequest({
      request_id: this.id(),
      presence: this.presence,
      ...(mail === undefined ? {} : { mail }),
    });
    const answer = decodeHeartbeatAnswer(await this.ask("heartbeat", body));
    if ("refusal" in answer) throw new Error(`the heartbeat is ${answer.refusal.code}`);
    return answer.result;
  }

  async known() {
    const { mail } = await this.beat();
    if (mail?.state !== "known") throw new Error("the mail part is unknown");
    return mail;
  }
}

function bench() {
  const clock = new Timeline(START);
  const service = new SessionService(clock);
  const store = (n: number, about: { readonly project?: string; readonly kind?: string } = {}) =>
    service.store(SESSION, { id: digest(n), body: envelopeText(`m${n}`), ...about });
  return {
    clock,
    service,
    store,
    program: new Program(service, clock),
    pass: (ms: number) => clock.runUntil(clock.now() + ms),
  };
}

const numbers = (page: SessionMailPage) => page.copies.map(({ seq }) => Number(seq));
const rules = (service: SessionService) => service.broken.map(({ rule }) => rule);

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

describe("the list", () => {
  test("a resumed session without a list hears of one gap, and a new session of none", async () => {
    const fresh = bench();
    await fresh.program.signIn();
    expect((await fresh.program.page()).gaps).toEqual([]);
    const resumed = bench();
    await resumed.program.list();
    await resumed.program.stored({ whole: true, add: [A] });
    expect((await resumed.program.page()).gaps).toEqual([lost(0)]);
  });

  test("`new_session` hides no store that was lost between the two calls", async () => {
    const { service, program } = bench();
    await program.list({ new_session: true });
    service.restore({ log: service.moment().log }, { log: "log-2" });
    await program.stored({ whole: true, new_session: true, add: [A] });
    expect((await program.page()).gaps).toEqual([lost(0)]);
  });

  test("a change stands only on the list in force, and a second whole list is not merged", async () => {
    const { service, clock, program } = bench();
    const { log_id } = await program.signIn();
    const base = { log_id, list_seq: 1n };
    expect(await program.stored({ start: false, base, add: [B] })).toMatchObject({
      list: { list_seq: 2n, list_id: "list-1", topics: [A, B] },
    });
    const newer = { status: "changed", list: { list_seq: 2n, topics: [A, B] } };
    expect(await program.list({ start: false, base, remove: [A] })).toMatchObject(newer);
    const other = new Program(service, clock, "program-2");
    expect(await other.list()).toMatchObject(newer);
    expect(await other.list({ whole: true, add: [C] })).toMatchObject(newer);
    expect(await other.stored({ base: { log_id, list_seq: 2n }, remove: [A] })).toMatchObject({
      list: { list_seq: 3n, list_id: "list-2", topics: [B] },
    });
  });

  test("the same change twice: the second hears the state that it made", async () => {
    const { service, program, pass } = bench();
    const { log_id, list_seq } = await program.signIn();
    service.plan("list", { request: { twiceBy: 100 } });
    program.send("list", program.listBody({ start: false, base: { log_id, list_seq }, add: [B] }));
    await pass(100);
    const answers = program
      .answers()
      .slice(-2)
      .map(({ body }) => decodeSessionListAnswer(body));
    expect(answers).toMatchObject([
      { result: { status: "stored", list: { list_seq: 2n, topics: [A, B] } } },
      { result: { status: "changed", list: { list_seq: 2n, topics: [A, B] } } },
    ]);
  });

  test("one topic that is refused, waits or leaves something out holds up no other one", async () => {
    const { service, program } = bench();
    const { log_id, list_seq } = await program.signIn();
    service.topic(A, { leaves_out: ["direct_mail"] });
    service.topic(B, { refused: "a_later_word", instead: C });
    service.topic(C, { later: 30_000 });
    const open = "notifications.dispatch.ACME-4.>";
    const base = { log_id, list_seq };
    expect(await program.stored({ start: false, base, add: [B, C, open] })).toMatchObject({
      list: { topics: [A, open], leaves_out: [{ topic: A, what: ["direct_mail"] }] },
      refused: [{ topic: B, reason: "a_later_word", instead: C }],
      later: { topics: [C], retry_after_ms: 30_000 },
    });
  });

  test("own names are left out without a word, and what is no topic or another's is refused", async () => {
    const { program } = bench();
    const add = [
      `notifications.agent.${SESSION}`,
      `notifications.agent.subagent~${SESSION}~child`,
      "notifications.agent.another-session",
      "notifications.role.reviewer",
      "not a topic",
      A,
    ];
    await program.list({ new_session: true });
    expect(await program.stored({ whole: true, new_session: true, add })).toMatchObject({
      list: { topics: [A] },
      refused: [
        { topic: "notifications.agent.another-session", reason: "name_of_another_session" },
        { topic: "notifications.role.reviewer", reason: "private_lane" },
        { topic: "not a topic", reason: "not_a_topic" },
      ],
    });
  });

  test("a topic of a whole list that had to wait brings a gap since that list once it is taken", async () => {
    const { service, program, pass } = bench();
    service.topic(B, { later: 30_000 });
    await program.list();
    await program.stored({ whole: true, add: [A, B] });
    const gaps = [lost(0)];
    for (const gap of gaps) service.hostSaved(SESSION, gap);
    await program.page();
    await program.receipt({ gaps });
    await pass(30_000);
    service.topic(B);
    const base = { log_id: "log-1", list_seq: 1n };
    await program.stored({ start: false, base, add: [B] });
    expect((await program.page()).gaps).toEqual([lost(0)]);
  });

  test("a change beyond 64,000 bytes changes nothing, and a whole list takes what fits, in order", async () => {
    const { service, program } = bench();
    const many = Array.from(
      { length: 700 },
      (_, n) => `notifications.dispatch.${n}.${"x".repeat(70)}`
    );
    const { log_id, list_seq } = await program.signIn();
    const base = { log_id, list_seq };
    expect(await program.list({ start: false, base, add: many })).toEqual({
      code: "list_too_large",
    });
    expect(service.list(SESSION)?.topics).toEqual([A]);
    const other = bench().program;
    await other.list({ new_session: true });
    const { list, refused } = await other.stored({ whole: true, new_session: true, add: many });
    expect(JSON.stringify(list.topics).length).toBeLessThanOrEqual(64_000);
    expect(JSON.stringify(many.slice(0, list.topics.length + 1)).length).toBeGreaterThan(63_990);
    expect([...list.topics, ...refused.map(({ topic }) => topic)]).toEqual(many);
    expect(new Set(refused.map(({ reason }) => reason))).toEqual(new Set(["list_full"]));
  });

  test("an end counts only by the present list's id, ends the topics alone and is no loss", async () => {
    const { service, program, store } = bench();
    const first = await program.signIn();
    const { list } = await program.stored({ base: first });
    expect(await program.end(first.list_id)).toEqual({ status: "ended" });
    expect(service.list(SESSION)?.topics).toEqual([A]);
    expect(await program.end(list.list_id)).toEqual({ status: "ended" });
    expect(service.list(SESSION)).toBeUndefined();
    expect((await program.known()).list_seq).toBeNull();
    expect(await program.mail()).toEqual({ code: "no_list" });
    store(1);
    expect(await program.list({ base: list })).toEqual({ status: "no_list" });
    await program.stored({ whole: true, base: list, add: [B] });
    expect(await program.page()).toMatchObject({ gaps: [], copies: [{ seq: 1n }] });
  });

  test("a presence that cannot be written leaves the list unchanged", async () => {
    const { service, program } = bench();
    const { log_id, list_seq } = await program.signIn();
    service.settings.canWritePresence = false;
    expect(await program.list({ base: { log_id, list_seq }, add: [B] })).toEqual(TRY_AGAIN);
    expect(service.list(SESSION)).toMatchObject({ list_seq: 1n, topics: [A] });
  });

  test("a gap that cannot be noted holds the list, the mail and the heartbeat's mail part", async () => {
    const { service, program } = bench();
    service.settings.canNoteGaps = false;
    await program.list();
    expect(await program.list({ whole: true, add: [A] })).toEqual(TRY_AGAIN);
    expect(service.list(SESSION)).toBeUndefined();
    service.settings.canNoteGaps = true;
    await program.stored({ whole: true, add: [A] });
    service.settings.canNoteGaps = false;
    service.restore({ log: service.moment().log }, { log: "log-2" });
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect(await program.beat()).toMatchObject({
      presence: "stands",
      mail: { state: "unknown", retry_after_ms: 1_000 },
    });
  });

  test("a name in `replaces` is unknown here, and the list is stored", async () => {
    const { program } = bench();
    const { log_id, list_seq } = await program.signIn();
    const base = { log_id, list_seq };
    expect(await program.stored({ base, replaces: ["an-earlier-session"] })).toMatchObject({
      replaced: new Map([["an-earlier-session", { status: "unknown" }]]),
    });
    expect((await program.list({ replaces: [] })) as object).not.toHaveProperty("replaced");
  });
});

describe("a store set back to an earlier moment", () => {
  test("the log under a new id: the list goes back above, and no ended topic returns", async () => {
    const { service, program } = bench();
    const { log_id, list_seq } = await program.signIn([A, B]);
    const earlier = service.moment();
    await program.stored({ start: false, base: { log_id, list_seq }, remove: [A] });
    service.restore({ log: earlier.log }, { log: "log-2" });
    expect(service.gaps(SESSION)).toEqual([]);
    expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 2n, gaps: true });
    const changed = { status: "changed", list: { log_id: "log-2", list_seq: 2n, topics: [B] } };
    expect(await program.list({ base: { log_id, list_seq: 2n } })).toMatchObject(changed);
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("the log under its own id: every call waits for the old number, then the list goes above it", async () => {
    const { service, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    const earlier = service.moment();
    store(1);
    await program.stored({ start: false, base: { log_id, list_seq }, add: [B] });
    service.restore({ log: earlier.log });
    const base = { log_id, list_seq: 3n };
    expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    service.growLog(3n);
    expect(await program.list({ start: false, base })).toMatchObject({
      status: "changed",
      list: { list_seq: 4n, topics: [A, B] },
    });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("the records alone: the log's list counts, the place is the old one, and a start is asked for", async () => {
    const { service, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    await program.page();
    const earlier = service.moment();
    service.hostHandled(SESSION, digest(1));
    await program.receipt({ place: at(1, 2) });
    await program.stored({ start: false, base: { log_id, list_seq }, add: [B] });
    service.restore({ records: earlier.records }, { records: "records-2" });
    expect(await program.known()).toMatchObject({
      list_seq: 3n,
      gaps: true,
      replaces_wanted: true,
    });
    expect(await program.page()).toMatchObject({ copies: [{ seq: 1n }] });
    const base = { log_id, list_seq: 3n };
    expect((await program.stored({ base })).list.topics).toEqual([A, B]);
    expect((await program.known()).replaces_wanted).toBe(false);
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("the records from before the session: its record is lost and not taken for a new session's", async () => {
    const { service, program } = bench();
    const earlier = service.moment();
    await program.signIn();
    service.restore({ records: earlier.records });
    expect(await program.known()).toMatchObject({
      list_seq: 1n,
      gaps: true,
      replaces_wanted: true,
    });
  });

  test("an own end that the records lost still stands in the log", async () => {
    const { service, program } = bench();
    const { list_id } = await program.signIn();
    const earlier = service.moment();
    await program.end(list_id);
    service.restore({ records: earlier.records });
    expect((await program.known()).list_seq).toBeNull();
    expect(await program.list()).toEqual({ status: "no_list" });
  });

  test("both under their own ids: the older list stays in force until the lost one comes whole", async () => {
    const { service, clock, program } = bench();
    const { log_id, list_seq } = await program.signIn();
    const { log, records } = service.moment();
    await program.stored({ start: false, base: { log_id, list_seq }, add: [B] });
    service.restore({ log, records });
    expect(await program.known()).toMatchObject({ list_seq: 1n, gaps: false });
    const base = { log_id, list_seq: 2n };
    expect(await program.list({ base })).toEqual(TRY_AGAIN);
    service.growLog(2n);
    expect(await program.list({ base })).toEqual({ status: "no_list" });
    expect(await program.list({ base })).toEqual({ status: "no_list" });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
    const other = new Program(service, clock, "program-2");
    expect(await other.list()).toMatchObject({ status: "changed", list: { list_seq: 1n } });
    expect(await program.stored({ whole: true, base, add: [A, B] })).toMatchObject({
      list: { list_seq: 3n, topics: [A, B] },
    });
    expect(await other.list({ whole: true, base, add: [C] })).toMatchObject({ status: "changed" });
  });

  test("both under new ids: no base counts until one program has stored its whole list", async () => {
    const { service, clock, program } = bench();
    const { log_id, list_seq } = await program.signIn();
    const { log, records } = service.moment();
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 1n, gaps: true });
    expect(await program.list()).toEqual({ status: "no_list" });
    expect(await program.list({ base: { log_id, list_seq } })).toEqual({ status: "no_list" });
    expect(await program.stored({ whole: true, add: [B] })).toMatchObject({
      list: { log_id: "log-2", list_seq: 2n, topics: [B] },
    });
    const other = new Program(service, clock, "program-2");
    expect(await other.list()).toMatchObject({ status: "changed", list: { topics: [B] } });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("the mailboxes: a noted number keeps the place up to it, and a second loss keeps nothing", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    const { mailboxes } = service.moment();
    await program.page();
    for (const n of [1, 2, 3]) service.hostHandled(SESSION, digest(n));
    await program.receipt({ place: at(3, 4) });
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" }, 2n);
    expect(numbers(await program.page())).toEqual([3]);
    expect(service.place(SESSION)).toEqual(at(2, 3));
    service.restore({ mailboxes }, { mailboxes: "mailbox-3" }, 2n);
    service.restore({ mailboxes }, { mailboxes: "mailbox-4" }, 2n);
    expect(numbers(await program.page())).toEqual([1, 2, 3]);
    expect(service.place(SESSION)).toEqual(at(0, 0));
  });

  test("the log alone: copies and places of the log before keep its name, and a message can come twice", async () => {
    const { service, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    await program.list({ base: { log_id, list_seq } });
    await program.stored({ base: { log_id: "log-2", list_seq: 1n } });
    store(2);
    service.copyAgain(SESSION, digest(1));
    const { log_id: now, copies } = await program.page();
    expect(now).toBe("log-2");
    expect(copies).toMatchObject([
      { ...at(1, 2), message_id: digest(1) },
      { ...at(2, 4, "log-2"), message_id: digest(2) },
      { ...at(3, 2, "log-2"), message_id: digest(1), before: 2n },
    ]);
    service.hostHandled(SESSION, digest(1));
    const handled = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    expect(await program.receipt({ log_id: "log-2", place: at(1, 2), handled })).toEqual(at(1, 2));
    expect(service.broken).toEqual([]);
  });

  test("the mailboxes take no old id, since the contract gives each loss a new one", () => {
    const { service } = bench();
    expect(() => service.restore({ mailboxes: service.moment().mailboxes })).toThrow("new id");
  });
});

describe("the page", () => {
  test("a page ends at its size, and what the rights hide is passed over by its number", async () => {
    const { service, clock, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    store(2, { project: "OTHER" });
    store(3, { kind: "too_large" });
    store(4, { kind: "project_removed", project: "GONE" });
    store(5, { project: "OTHER" });
    service.settings.pageSize = 2;
    const first = await program.page();
    expect(first.copies).toMatchObject([
      { seq: 1n, kind: "message", handled_elsewhere: "no", before: 0n },
      { seq: 3n, kind: "too_large", before: 2n },
    ]);
    expect(first).toMatchObject({ more: true, through: new Map([[SESSION, at(3, 4)]]) });
    const second = await program.page({ after: 3 });
    expect(second.copies).toMatchObject([{ kind: "project_removed", origin_project: "GONE" }]);
    expect(second).toMatchObject({ more: false, through: new Map([[SESSION, at(5, 6)]]) });
    const wider = new Program(service, clock, "program-1", rightsTo("ACME", "OTHER"));
    await wider.stored({ start: false, base: { log_id, list_seq } });
    service.settings.pageSize = 100;
    expect(numbers(await wider.page())).toEqual([1, 2, 3, 4, 5]);
  });

  test("a page stays within one NATS answer, and the largest copy goes alone", async () => {
    const { service, program } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) {
      service.store(SESSION, { id: digest(n), body: "x".repeat(n === 1 ? 999_998 : 400_000) });
    }
    const bytes = await program.ask("mail", program.mailBody());
    expect(bytes.length).toBeLessThanOrEqual(1_048_576);
    expect(decodeSessionMailAnswer(bytes)).toMatchObject({ result: { more: true, copies: [{}] } });
    expect(await program.page({ after: 1 })).toMatchObject({ more: false, copies: [{}, {}] });
  });

  test("a page ends before a copy that cannot be judged now, with its wait", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    service.hold(2n, 3_000);
    expect(await program.page()).toMatchObject({
      copies: [{ seq: 1n }],
      more: false,
      retry_after_ms: 3_000,
      through: new Map([[SESSION, at(1, 2)]]),
    });
    service.hold(2n);
    expect(numbers(await program.page({ after: 1 }))).toEqual([2, 3]);
  });

  test("a service that is behind says nothing without `reach`, and waits for a number that it hears", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    await program.page();
    store(2);
    service.settings.seesUpTo = 1n;
    expect((await program.known()).newest).toEqual(new Map([[SESSION, 1n]]));
    const silent = await program.page({ after: 1 });
    expect(silent.copies).toEqual([]);
    expect(silent.retry_after_ms).toBeUndefined();
    expect(await program.page({ after: 1, reach: 2 })).toMatchObject({ retry_after_ms: 1_000 });
    service.settings.seesUpTo = undefined;
    expect(numbers(await program.page({ after: 1, reach: 2 }))).toEqual([2]);
  });

  test("a copy that no server can read is one gap by its number, and comes once it can be read", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    service.loseCopy(SESSION, 2n);
    expect(await program.page()).toMatchObject({
      gaps: [lost(0, 2)],
      copies: [{ seq: 1n }, { seq: 3n }],
      through: new Map([[SESSION, at(3, 4)]]),
    });
    expect((await program.page()).gaps).toEqual([lost(0, 2)]);
    service.findCopy(SESSION, 2n);
    expect(numbers(await program.page())).toEqual([1, 2, 3]);
  });

  test("fan-out's entry comes live as a gap with a number, and in a page only as a gap", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    await program.page();
    store(1);
    service.storeGap(SESSION, { last_lost_log_seq: 9n });
    store(2);
    await pass(0);
    expect(program.live()).toMatchObject([
      { kind: "message", seq: 1n },
      { kind: "gap", seq: 2n },
      { kind: "message", seq: 3n, before: 2n },
    ]);
    expect(await program.page()).toMatchObject({
      gaps: [lost(0)],
      copies: [{ seq: 1n }, { seq: 3n }],
    });
    service.storeGap(SESSION, { last_lost_log_seq: 9n });
    expect((await program.page()).through).toEqual(new Map([[SESSION, at(4, 9)]]));
    const other = bench();
    await other.program.signIn();
    other.service.storeGap(SESSION);
    expect((await other.program.page()).through).toEqual(new Map([[SESSION, at(1, 0)]]));
  });

  test("a copy that the service cannot read goes out by its name and kind, and spoils no other", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1, { kind: "a_later_kind" });
    service.store(SESSION, { id: digest(2), body: "{}", isDamaged: true });
    store(3);
    expect((await program.page()).copies).toMatchObject([
      { kind: "newer_format", word: "a_later_kind", message_id: digest(1) },
      { kind: "unreadable", word: "message", message_id: digest(2) },
      { kind: "message" },
    ]);
  });

  test("unread mail ends after 72 hours as a loss, and hidden mail that was passed does not", async () => {
    const { program, store, pass } = bench();
    await program.signIn();
    store(1, { project: "OTHER" });
    await program.page();
    await program.receipt({ place: at(1, 2) });
    await pass(40 * HOUR);
    store(2);
    await program.beat();
    await pass(40 * HOUR);
    expect(await program.known()).toMatchObject({ list_seq: 1n, gaps: false });
    await pass(33 * HOUR);
    expect(await program.page()).toMatchObject({
      gaps: [lost(113 * HOUR, 2)],
      copies: [],
      through: new Map([[SESSION, at(2, 3)]]),
    });
  });

  test("a session that was away for 73 hours has no list, and hears of one gap", async () => {
    const { service, program, store, pass } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    await pass(73 * HOUR);
    expect(store(2)).toBeUndefined();
    const base = { log_id, list_seq };
    expect(await program.list({ base })).toEqual({ status: "no_list" });
    await program.stored({ whole: true, base, add: [A] });
    expect(await program.page()).toMatchObject({ gaps: [lost(73 * HOUR)], copies: [] });
    expect(service.broken).toEqual([]);
  });

  test("the last handled copy stands only in a page that is read from the place", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    await program.page();
    service.hostHandled(SESSION, digest(3));
    const handled = { log_id: "log-1", log_seq: 4n, message_id: digest(3) };
    expect(await program.receipt({ handled })).toEqual(at(0, 0));
    expect((await program.page()).host_handled).toEqual(handled);
    expect((await program.page({ after: 1 })).host_handled).toBeUndefined();
  });
});

describe("the receipt", () => {
  test("neither the place nor the last handled copy goes back", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2]) store(n);
    await program.page();
    for (const n of [1, 2]) service.hostHandled(SESSION, digest(n));
    const second = { log_id: "log-1", log_seq: 3n, message_id: digest(2) };
    expect(await program.receipt({ place: at(2, 3), handled: second })).toEqual(at(2, 3));
    const first = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    expect(await program.receipt({ place: at(1, 2), handled: first })).toEqual(at(2, 3));
    expect(service.handled(SESSION)).toEqual(second);
    expect(service.left(SESSION)).toEqual([]);
  });

  test("a late receipt under earlier rights moves no place, and the rest of it counts", async () => {
    const { service, clock, program, store, pass } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    store(2, { project: "OTHER" });
    const gap = service.noteGap(SESSION);
    const { through } = await program.page();
    service.hostHandled(SESSION, digest(1));
    service.hostSaved(SESSION, gap);
    service.plan("receipt", { request: { lateBy: 50 } });
    const handled = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    program.send(
      "receipt",
      program.receiptBody({ place: through.get(SESSION), handled, gaps: [gap] })
    );
    const wider = new Program(service, clock, "program-1", rightsTo("ACME", "OTHER"));
    await wider.stored({ start: false, base: { log_id, list_seq } });
    await pass(50);
    expect(service.place(SESSION)).toEqual(at(0, 0));
    expect(service.handled(SESSION)).toEqual(handled);
    expect(service.gaps(SESSION)).toEqual([]);
    expect(numbers(await wider.page())).toEqual([1, 2]);
    expect(service.broken).toEqual([]);
  });

  test("a last handled copy of the present log replaces one of a log that is gone, never the other way", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    await program.page();
    service.hostHandled(SESSION, digest(1));
    const old = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    await program.receipt({ handled: old });
    service.restore({ log: service.moment().log }, { log: "log-2" });
    await program.known();
    service.copyAgain(SESSION, digest(1));
    const now = { log_id: "log-2", log_seq: 2n, message_id: digest(1) };
    await program.receipt({ log_id: "log-2", handled: now });
    await program.receipt({ log_id: "log-2", handled: old });
    expect(service.handled(SESSION)).toEqual(now);
  });

  test("two losses in one moment have two names, and a receipt ends the one that it names whole", async () => {
    const { service, program } = bench();
    await program.signIn();
    const first = service.noteGap(SESSION);
    const second = service.noteGap(SESSION);
    expect([first, second]).toEqual([lost(0), lost(1)]);
    await program.page();
    service.hostSaved(SESSION, first);
    await program.receipt({ gaps: [first] });
    expect((await program.page()).gaps).toEqual([second]);
  });

  test("a 33rd gap is joined with the one before it, and the old name ends nothing", async () => {
    const { service, program } = bench();
    await program.signIn();
    for (let n = 1; n <= 32; n += 1) service.noteGap(SESSION, { last_lost: BigInt(n) });
    const old = lost(0, 32);
    service.hostSaved(SESSION, old);
    await program.page();
    service.noteGap(SESSION, { last_lost: 33n });
    await program.receipt({ gaps: [old] });
    const { gaps } = await program.page();
    expect(gaps).toHaveLength(32);
    expect(gaps.slice(-2)).toEqual([lost(0, 31), lost(-1, 33)]);
    service.noteGap(SESSION);
    expect(service.gaps(SESSION).at(-1)).toEqual(lost(-2));
  });
});

describe("the refusal", () => {
  test("a refusal sent again tells the sender once, and no page brings the copy any more", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    store(2);
    await program.page();
    const reason = { kind: "newer_format", format: 3 };
    service.plan("refuse", { answer: "lost" });
    program.send("refuse", program.refuseBody(1, reason));
    expect(await program.refuse(1, reason)).toBe("refused");
    expect(service.notices).toEqual([
      { session: SESSION, seq: 1n, reason, notice: "1".padStart(32, "0") },
    ]);
    expect(numbers(await program.page())).toEqual([2]);
    expect(await program.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
    expect(service.broken).toEqual([]);
  });

  test("a copy that is hidden, lost, passed or never there is not here, and nobody is told", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    store(2, { project: "OTHER" });
    store(3);
    await program.page();
    service.hostHandled(SESSION, digest(1));
    await program.receipt({ place: at(1, 2) });
    service.loseCopy(SESSION, 3n);
    for (const seq of [1, 2, 3, 4]) expect(await program.refuse(seq)).toBe("not_here");
    expect(service.notices).toEqual([]);
  });
});

describe("live copies", () => {
  test("a copy comes on the live subject with the headers of the contract and of NATS, in stored order", async () => {
    const { service, clock, program, store, pass } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    await pass(0);
    const wider = new Program(service, clock, "program-1", rightsTo("ACME", "OTHER"));
    await wider.stored({ start: false, base: { log_id, list_seq } });
    store(2);
    await pass(0);
    expect(program.live()).toMatchObject([{ seq: 1n }]);
    const frame = wider.frames.find(({ kind }) => kind === "live");
    expect(frame?.subject).toBe(sessionLiveSubject(SESSION, wider.context));
    expect(Object.fromEntries(frame?.headers ?? [])).toMatchObject({
      "Envoy-Mailbox-Id": "mailbox-1",
      "Envoy-Mailbox-Before": "1",
      "Envoy-Log-Id": "log-1",
      "Envoy-Log-Seq": "4",
      "Envoy-List-Seq": "3",
      "Envoy-Message-Id": digest(2),
      "Envoy-Kind": "message",
      "Nats-Stream": "ENVOY_MAILBOXES",
      "Nats-Subject": sessionMailboxSubject(SESSION, wider.context),
      "Nats-Sequence": "2",
      "Nats-Last-Sequence": "0",
    });
  });

  test("what the list's rights hide is stored and never sent", async () => {
    const { program, store, pass } = bench();
    await program.signIn();
    store(1, { project: "OTHER" });
    store(2);
    await pass(0);
    expect(program.live()).toMatchObject([{ seq: 2n, before: 1n }]);
  });

  test("a late live copy holds the later ones back, and a connection that is gone gets none", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    service.planLive(program.connection, { lateBy: 100 });
    store(1);
    store(2);
    await pass(99);
    expect(program.live()).toEqual([]);
    await pass(1);
    expect(program.live()).toMatchObject([{ seq: 1n }, { seq: 2n }]);
    store(3);
    service.disconnect(program.connection);
    await pass(0);
    expect(program.live()).toHaveLength(2);
  });

  test("a changed or missing header and a spoiled body reach the session as they are", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    service.planLive(
      program.connection,
      { headers: { "Envoy-Mailbox-Before": null } },
      { headers: { "Envoy-Kind": "a_later_kind" } },
      { body: "{" }
    );
    for (const n of [1, 2, 3]) store(n);
    store(4, { kind: "another_later_kind" });
    await pass(0);
    expect(program.live()).toMatchObject([
      { seq: 1n, kind: "unreadable", word: "message" },
      { seq: 2n, kind: "newer_format", word: "a_later_kind" },
      { seq: 3n, kind: "unreadable", before: 2n, list_seq: 1n },
      { seq: 4n, kind: "newer_format", word: "another_later_kind" },
    ]);
    expect(numbers(await program.page())).toEqual([1, 2, 3, 4]);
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

describe("what a caller broke", () => {
  async function opened() {
    const all = bench();
    const { service, program, store } = all;
    const list = await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    store(4, { project: "OTHER" });
    await program.page();
    for (const n of [1, 3]) service.hostHandled(SESSION, digest(n));
    return { ...all, list };
  }

  test("a receipt that passes an open copy names it, and one over handled and hidden copies is right", async () => {
    const { service, program } = await opened();
    await program.receipt({ place: at(3, 4) });
    expect(service.broken).toEqual([
      { at: START, rule: "unfinished", connection: program.connection, verb: "receipt", seq: 2n },
    ]);
    const other = await opened();
    other.service.hostHandled(SESSION, digest(2));
    await other.program.receipt({ place: at(4, 5) });
    expect(other.service.broken).toEqual([]);
  });

  test("a refused copy is finished only once the refusal has its answer", async () => {
    const { service, program, pass } = await opened();
    service.plan("refuse", { answer: { lateBy: 100 } });
    program.send("refuse", program.refuseBody(2, { kind: "host_refused" }));
    await pass(0);
    await program.receipt({ place: at(2, 3) });
    expect(rules(service)).toEqual(["unfinished"]);
    const other = await opened();
    await other.program.refuse(2);
    await other.program.receipt({ place: at(3, 4) });
    expect(rules(other.service)).toEqual([]);
  });

  test("a refused message is finished under each number that it has", async () => {
    const { service, clock, program } = await opened();
    await program.refuse(2);
    service.copyAgain(SESSION, digest(2));
    await clock.runUntil(clock.now());
    await program.receipt({ place: at(5, 3) });
    expect(rules(service)).toEqual([]);
  });

  test("a late refusal answer stays bound to the request's mailbox and message", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    const empty = service.moment().mailboxes;
    service.planLive(program.connection, "lost");
    store(1);
    await program.page();
    service.plan("refuse", { answer: { lateBy: 10_000 } });
    program.send("refuse", program.refuseBody(1, { kind: "host_refused" }));
    await pass(0);
    service.restore({ mailboxes: empty }, { mailboxes: "mailbox-2" });
    service.planLive(program.connection, "lost");
    store(2);
    await program.page();
    await pass(10_000);
    await program.receipt({ mailbox_id: "mailbox-2", place: at(1, 3) });
    expect(rules(service)).toEqual(["unfinished"]);
    expect(service.broken[0]?.seq).toBe(1n);
  });

  test("a copy that ended while the host has it open still holds the place", async () => {
    const { service, program } = await opened();
    service.loseCopy(SESSION, 2n);
    await program.page();
    await program.receipt({ place: at(3, 4) });
    expect(rules(service)).toEqual([]);
    const other = await opened();
    other.service.hostHas(SESSION, digest(2));
    other.service.loseCopy(SESSION, 2n);
    await other.program.page();
    await other.program.receipt({ place: at(3, 4) });
    expect(rules(other.service)).toEqual(["unfinished"]);
  });

  test("an open host call still holds the receipt's place after its project is hidden", async () => {
    const { service, clock, program, store } = bench();
    const base = await program.signIn();
    store(1);
    await program.page();
    service.hostHas(SESSION, digest(1));
    const shrunk = new Program(service, clock, program.name, rightsTo());
    await shrunk.stored({ start: false, base });
    expect((await shrunk.page()).copies).toEqual([]);
    await shrunk.receipt({ place: at(1, 2) });
    expect(rules(service)).toEqual(["unfinished"]);
  });

  test("a receipt before the first page, or beyond what came on this connection", async () => {
    const { service, clock, program, store, list } = await opened();
    service.hostHandled(SESSION, digest(2));
    service.planLive(program.connection, "lost");
    store(5);
    store(6);
    for (const n of [5, 6]) service.hostHandled(SESSION, digest(n));
    await clock.runUntil(clock.now());
    await program.receipt({ place: at(6, 7) });
    expect(rules(service)).toEqual(["beyond_reading"]);
    const next = new Program(service, clock);
    await next.stored({ start: false, base: list });
    await next.receipt({ place: at(6, 7) });
    expect(rules(service)).toEqual(["beyond_reading", "before_page"]);
  });

  test("a live copy that follows the reading extends it, and one across a hole does not", async () => {
    const { service, clock, program, store } = await opened();
    service.hostHandled(SESSION, digest(2));
    store(5);
    service.hostHandled(SESSION, digest(5));
    await clock.runUntil(clock.now());
    await program.receipt({ place: at(5, 6) });
    expect(rules(service)).toEqual([]);
  });

  test("a place with another copy's number in the log, and a last handled copy that the host did not handle", async () => {
    const { service, program } = await opened();
    await program.receipt({ place: at(1, 4) });
    await program.receipt({ handled: { log_id: "log-1", log_seq: 3n, message_id: digest(2) } });
    await program.receipt({ handled: { log_id: "log-2", log_seq: 4n, message_id: digest(3) } });
    expect(rules(service)).toEqual(["place_number", "handled", "handled_number"]);
  });

  test("a gap that the host has not saved", async () => {
    const { service, program } = await opened();
    const gap = service.noteGap(SESSION);
    await program.page();
    await program.receipt({ gaps: [gap] });
    expect(rules(service)).toEqual(["gap_not_saved"]);
  });

  test("reads: before the list under these rights, from an unheard number, and one that ignores a wait", async () => {
    const { service, clock, program } = await opened();
    await program.page({ after: 9 });
    await program.page({ after: 4, reach: 9 });
    expect(rules(service)).toEqual(["beyond_reading", "reach"]);
    const wider = new Program(service, clock, "program-1", rightsTo("ACME", "OTHER"));
    await clock.runUntil(clock.now() + 1_000);
    await wider.page();
    expect(rules(service).at(-1)).toBe("mail_before_list");
    service.hold(2n, 3_000);
    await program.page();
    await clock.runUntil(clock.now() + 2_999);
    await program.page();
    expect(rules(service).at(-1)).toBe("before_wait");
    await clock.runUntil(clock.now() + 3_000);
    const before = service.broken.length;
    await program.page();
    expect(service.broken).toHaveLength(before);
  });

  test("a wait that a page names ends with that page's mailbox, and one of the service does not", async () => {
    const { service, clock, program } = await opened();
    service.hold(2n, 3_000);
    await program.page();
    const { mailboxes } = service.moment();
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" });
    await program.known();
    await program.mail();
    expect(rules(service)).toEqual([]);
    service.plan("mail", { answer: { tryAgain: 3_000 } });
    await program.mail();
    service.restore({ mailboxes }, { mailboxes: "mailbox-3" });
    await clock.runUntil(clock.now() + 1_000);
    await program.known();
    await program.mail();
    expect(rules(service)).toEqual(["before_wait"]);
  });

  test("a second call of its kind while one is open, and one at once after a bad request", async () => {
    const { service, program, pass } = await opened();
    service.plan("mail", { answer: "lost" });
    program.send("mail", program.mailBody());
    await pass(4_999);
    program.send("mail", program.mailBody());
    await pass(5_000);
    expect(rules(service)).toEqual(["one_at_a_time"]);
    service.plan("mail", { answer: "bad_request" }, { answer: { unknownCode: "a_later_code" } });
    await program.mail();
    await program.mail();
    expect(rules(service)).toEqual(["one_at_a_time", "after_bad_request"]);
    await program.beat();
    await program.mail();
    expect(rules(service)).toEqual(["one_at_a_time", "after_bad_request"]);
  });

  test("the answer to an older call leaves a newer one of its kind under way", async () => {
    const { service, program, pass } = await opened();
    service.plan("mail", { answer: { lateBy: 6_000 } }, { answer: "lost" });
    program.send("mail", program.mailBody());
    await pass(5_000);
    program.send("mail", program.mailBody());
    const answers = program.answers().length;
    await pass(1_000);
    expect(program.answers()).toHaveLength(answers + 1);
    program.send("mail", program.mailBody());
    expect(rules(service)).toEqual(["one_at_a_time"]);
    await pass(5_000);
    program.send("mail", program.mailBody());
    expect(rules(service)).toEqual(["one_at_a_time"]);
  });

  test("an answer with the id of another request changes nothing", async () => {
    const { service, program, pass } = await opened();
    const refusal = { code: "unavailable", retry_after_ms: 60_000 };
    const raw = JSON.stringify({ request_id: "f".repeat(32), refusal });
    service.plan("mail", { answer: { raw } });
    program.send("mail", program.mailBody());
    await pass(4_999);
    program.send("mail", program.mailBody());
    expect(rules(service)).toEqual(["one_at_a_time"]);
    await pass(5_000);
    program.send("mail", program.mailBody());
    expect(rules(service)).toEqual(["one_at_a_time"]);
  });

  test("a regular heartbeat after bad_request is the permitted recovery call", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    service.plan("heartbeat", { answer: "bad_request" });
    const request = encodeHeartbeatRequest({ request_id: program.id(), presence: program.presence, mail: {} });
    expect(decodeHeartbeatAnswer(await program.ask("heartbeat", request))).toMatchObject({
      refusal: { code: "bad_request" },
    });
    await pass(90_000);
    await program.beat();
    expect(rules(service)).toEqual([]);
  });

  test("a call without its rights is a fault also where the request is lost", async () => {
    const { service, program, pass } = await opened();
    service.plan("mail", { request: "lost" });
    program.send("mail", program.mailBody(), { headers: [] });
    await pass(0);
    expect(service.broken).toMatchObject([{ rule: "authority", verb: "mail" }]);
  });

  test("lists: a change before the sign-in, `whole` that nobody asked for, `new_session` after `stored`", async () => {
    const { service, clock, program, list } = await opened();
    await program.list({ whole: true, base: list, new_session: true, add: [A] });
    const other = new Program(service, clock, "program-2");
    await other.list({ start: false, base: list });
    expect(rules(service)).toEqual(["whole", "new_session", "no_start"]);
  });

  test("a refusal under the number of a store that is gone", async () => {
    const { service, program } = await opened();
    const { mailboxes } = service.moment();
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" });
    await program.known();
    await program.refuse(2, { kind: "unreadable" }, "mailbox-2");
    expect(rules(service)).toEqual(["before_page"]);
  });
});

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
