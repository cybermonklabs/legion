import { describe, expect, test } from "bun:test";
import {
  decodeSessionMailAnswer,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import {
  A,
  at,
  bench,
  digest,
  HOUR,
  lost,
  noList,
  numbers,
  openLost,
  Program,
  rightsTo,
  SESSION,
} from "../../test/native/session-mail/bench";

describe("the page", () => {
  test("a page ends at its size, and what the rights hide is passed over by its number", async () => {
    const { service, clock, program, store } = bench();
    const base = await program.signIn();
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
    expect(first).toEqual(
      expect.objectContaining({ more: true, through: new Map([[SESSION, at(3, 4)]]) })
    );
    const second = await program.page({ after: 3 });
    expect(second.copies).toMatchObject([{ kind: "project_removed", origin_project: "GONE" }]);
    expect(second).toEqual(
      expect.objectContaining({ more: false, through: new Map([[SESSION, at(5, 6)]]) })
    );
    const wider = new Program(service, clock, "program-1", rightsTo("ACME", "OTHER"));
    await wider.stored({ start: false, base });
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
    const page = await program.page();
    expect(page).toMatchObject({ copies: [{ seq: 1n }], more: false, retry_after_ms: 3_000 });
    expect(page.through).toEqual(new Map([[SESSION, at(1, 2)]]));
    service.hold(2n);
    expect(numbers(await program.page({ after: 1 }))).toEqual([2, 3]);
  });

  test("a service that is behind says nothing without `reach`, and waits for a number that it hears", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    await program.page();
    store(2);
    service.settings.seesUpTo = 1n;
    expect((await program.known()).newest).toEqual(new Map([[SESSION, 1n]]));
    const silent = await program.page({ after: 1 });
    expect(silent.copies).toEqual([]);
    expect(silent.retry_after_ms).toBeUndefined();
    await pass(2_999);
    expect(await program.page({ after: 1, reach: 2 })).toMatchObject({ retry_after_ms: 1_000 });
    expect(await program.page({ after: 1, reach: 3 })).toMatchObject({ retry_after_ms: 1_000 });
    await pass(1);
    expect(await program.page({ after: 1, reach: 2 })).toMatchObject({ retry_after_ms: 5_000 });
    service.settings.seesUpTo = undefined;
    expect(numbers(await program.page({ after: 1, reach: 2 }))).toEqual([2]);
  });

  test("a copy that no server can read is one gap by its number, and comes once it can be read", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    service.loseCopy(SESSION, 2n);
    const page = await program.page();
    expect(page).toMatchObject({ gaps: [openLost(0, 2)], copies: [{ seq: 1n }, { seq: 3n }] });
    expect(page.through).toEqual(new Map([[SESSION, at(3, 4)]]));
    expect((await program.page()).gaps).toEqual([openLost(0, 2)]);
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
    expect(await program.page()).toEqual(
      expect.objectContaining({
        gaps: [openLost(113 * HOUR, 2)],
        copies: [],
        through: new Map([[SESSION, at(2, 3)]]),
      })
    );
  });

  test("a session that was away for 73 hours has no list, and hears of one gap", async () => {
    const { program, store, pass } = bench();
    const base = await program.signIn();
    store(1);
    await pass(73 * HOUR);
    expect(store(2)).toBeUndefined();
    expect(await program.list({ base })).toEqual(noList(null));
    await program.stored({ whole: true, base, add: [A] });
    expect(await program.page()).toMatchObject({ gaps: [openLost(73 * HOUR)], copies: [] });
  });

  test("the last handled copy stands only in a page that is read from the place", async () => {
    const { program, store } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    await program.page();
    const handled = { log_id: "log-1", log_seq: 4n, message_id: digest(3) };
    expect(await program.receipt({ handled })).toEqual(at(0, 0));
    expect((await program.page()).host_handled).toEqual(handled);
    expect((await program.page({ after: 1 })).host_handled).toBeUndefined();
  });
});
describe("live copies", () => {
  test("a copy comes on the live subject with the headers of the contract and of NATS, in stored order", async () => {
    const { service, clock, program, store, pass } = bench();
    const base = await program.signIn();
    store(1);
    await pass(0);
    const wider = new Program(service, clock, "program-1", rightsTo("ACME", "OTHER"));
    await wider.stored({ start: false, base });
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
