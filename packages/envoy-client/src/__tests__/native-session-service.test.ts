import { describe, expect, test } from "bun:test";
import {
  decodeHeartbeatAnswer,
  decodeSessionListAnswer,
  decodeSessionMailAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  encodeHeartbeatRequest,
  encodeRoleRequestAuthority,
  ROLE_AUTHORITY_HEADER,
  sessionServiceReplyPrefix,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import {
  A,
  at,
  B,
  bench,
  HOUR,
  lost,
  numbers,
  Program,
  rightsTo,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";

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
        list_write: null,
        list_read: false,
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
        write: "1".padStart(32, "0"),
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
    const first = await program.signIn();
    for (const n of [1, 2, 3, 4]) store(n);
    await program.page();
    expect(await program.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
    service.disconnect(program.connection);
    const next = new Program(service, clock, "program-2");
    await next.stored({ base: first });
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
    expect(await program.known()).toEqual(
      expect.objectContaining({
        mailbox_id: "mailbox-2",
        newest: new Map([[SESSION, 1n]]),
        gaps: true,
      })
    );
    expect(await program.page()).toMatchObject({
      mailbox_id: "mailbox-2",
      gaps: [lost(-72 * HOUR, undefined, "mailbox-2")],
      copies: [{ seq: 1n }],
    });
  });

  test("two programs read the same page, and the second one's receipt is a success", async () => {
    const { service, clock, program, store } = bench();
    const first = await program.signIn();
    store(1);
    const other = new Program(service, clock, "program-2");
    await other.stored({ base: first });
    expect(numbers(await program.page())).toEqual([1]);
    expect(numbers(await other.page())).toEqual([1]);
    expect(await program.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
    expect(await other.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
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
    const first = await program.signIn();
    const own = encodeRoleRequestAuthority({ scope: program.rights });
    const others = encodeRoleRequestAuthority({ scope: rightsTo("OTHER") });
    for (const values of [[], [own, own], [others], ["{"]]) {
      const body = program.listBody({ start: false, base: first, add: [B] });
      const headers = values.map((value) => [ROLE_AUTHORITY_HEADER, value] as const);
      expect(decodeSessionListAnswer(await program.ask("list", body, { headers }))).toMatchObject({
        refusal: { code: "unavailable", retry_after_ms: 60_000 },
      });
    }
    expect(service.list(SESSION)?.topics).toEqual([A]);
  });

  test("a body that is no request of its verb is a bad request, and one without an id has no answer", async () => {
    const { program, pass } = bench();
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
  });

  test("a call on another session's subject goes nowhere", async () => {
    const { service, program, pass } = bench();
    const subject = sessionServiceSubject("mail", "another-session", program.context);
    program.send("mail", program.mailBody(), { subject });
    await pass(0);
    expect(service.asked).toEqual([]);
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
    expect(await program.known()).toEqual(
      expect.objectContaining({ list_seq: 2n, taken_off: taken })
    );
    service.topic(A);
    expect(await program.known()).toEqual(
      expect.objectContaining({ list_seq: 2n, taken_off: taken })
    );
    const base = service.list(SESSION) ?? null;
    const { list } = await program.stored({ start: false, base, saved: [A] });
    expect(list).toEqual(expect.objectContaining({ topics: [B], taken_off: new Map() }));
  });

  test("a topic that cannot be judged now stays followed", async () => {
    const { service, program } = bench();
    await program.signIn();
    service.topic(A, { later: 5_000 });
    expect(await program.known()).toEqual(
      expect.objectContaining({ list_seq: 1n, taken_off: new Map() })
    );
  });

  test("a known heartbeat says whether fan-out copies by its list", async () => {
    const { program } = bench();
    const none = { list_seq: null, list_write: null, list_read: false };
    expect(await program.known()).toMatchObject(none);
    const { list_id, write } = await program.signIn();
    expect(await program.known()).toMatchObject({
      list_seq: 1n,
      list_write: write,
      list_read: true,
    });
    await program.end(list_id);
    expect(await program.known()).toMatchObject(none);
  });
});
