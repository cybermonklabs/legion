import { describe, expect, test } from "bun:test";
import {
  decodeSessionLiveCopy,
  decodeSessionMailAnswer,
  type SessionMailPage,
  sessionLiveSubject,
  sessionMailboxSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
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
describe("review: the page", () => {
  test("a copy lost after a confirmed restore gap has a gap of its own", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    service.restore({ mailboxes: service.moment().mailboxes }, { mailboxes: "mailbox-2" });
    const { gaps } = await program.page();
    expect(gaps).toEqual([lost(0, undefined, "mailbox-2")]);
    for (const gap of gaps) service.hostSaved(SESSION, gap);
    await program.receipt({ mailbox_id: "mailbox-2", gaps });
    service.planLive(program.connection, "lost");
    store(1);
    service.loseCopy(SESSION, 1n);
    expect(await program.page()).toMatchObject({
      gaps: [lost(0, 1, "mailbox-2")],
      copies: [],
      through: new Map([[SESSION, at(1, 2)]]),
    });
  });

  test("a hidden later-kind copy has no live body, but its reduced name still comes on the page", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    service.store(SESSION, {
      id: digest(1),
      body: "hidden-body",
      kind: "a_later_kind",
      project: "OTHER",
    });
    await pass(0);
    expect(program.live()).toEqual([]);
    expect(await program.page()).toMatchObject({
      copies: [{ kind: "newer_format", message_id: digest(1), word: "a_later_kind" }],
      through: new Map([[SESSION, at(1, 2)]]),
    });
  });

  test("a gap entry without a log number keeps the log id of the number that it inherits", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    await program.known();
    service.storeGap(SESSION);
    expect((await program.page()).through).toEqual(new Map([[SESSION, at(2, 2)]]));
  });
});
describe("review: live copies", () => {
  test("a stored origin and publisher reach the session in a page and live", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    await program.page();
    const origin_subject = `notifications.legion.acme.input.v1.${SESSION}.instruction`;
    const about = { origin_subject, publisher: "daemon" };
    service.store(SESSION, { id: digest(1), body: envelopeText("m1"), ...about });
    await pass(0);
    expect(program.live()).toMatchObject([about]);
    expect((await program.page()).copies).toMatchObject([about]);
  });
});
