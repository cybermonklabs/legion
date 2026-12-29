import { describe, expect, test } from "bun:test";
import {
  decodeHeartbeatAnswer,
  encodeHeartbeatRequest,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import {
  A,
  at,
  bench,
  digest,
  Program,
  rightsTo,
  rules,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";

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

  test("a copy that the host put off holds the place only while the session may see it", async () => {
    const { service, clock, program, store } = bench();
    const base = await program.signIn();
    store(1);
    await program.page();
    service.hostHas(SESSION, digest(1));
    service.hostPutOff(SESSION, digest(1));
    const shrunk = new Program(service, clock, program.name, rightsTo());
    await shrunk.stored({ start: false, base });
    await shrunk.page();
    await shrunk.receipt({ place: at(1, 2) });
    expect(rules(service)).toEqual([]);
    const other = bench();
    await other.program.signIn();
    other.store(1);
    await other.program.page();
    other.service.hostHas(SESSION, digest(1));
    other.service.hostPutOff(SESSION, digest(1));
    await other.program.receipt({ place: at(1, 2) });
    expect(rules(other.service)).toEqual(["unfinished"]);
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
    const request = encodeHeartbeatRequest({
      request_id: program.id(),
      presence: program.presence,
      mail: {},
    });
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
describe("review: what a caller broke", () => {
  test("a refusal without an answer holds the place, also after a page leaves the copy out", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    await program.page();
    service.plan("refuse", { answer: "lost" });
    program.send("refuse", program.refuseBody(1, { kind: "host_refused" }));
    await pass(0);
    expect((await program.page()).copies).toEqual([]);
    await program.receipt({ place: at(1, 2) });
    expect(rules(service)).toEqual(["unfinished"]);
  });

  test("a new connection reads from the place first, under the rights of its newest list", async () => {
    const { service, clock, program, store } = bench();
    await program.signIn();
    store(1);
    await program.page();
    await new Program(service, clock).page({ after: 1 });
    expect(rules(service)).toEqual(["beyond_reading"]);
    const other = bench();
    const first = await other.program.signIn();
    await other.program.page();
    const wider = new Program(other.service, other.clock, "program-1", rightsTo("ACME", "OTHER"));
    await wider.stored({ start: false, base: first });
    await wider.page();
    await new Program(other.service, other.clock).page();
    expect(rules(other.service)).toEqual(["mail_before_list"]);
  });

  test("a live copy that the library has to drop changes nothing for the judge", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    await program.page();
    const foreign = sessionMailboxSubject("another-session", program.context);
    service.planLive(program.connection, { headers: { "Nats-Subject": foreign } });
    store(1);
    await pass(0);
    await program.page({ after: 1 });
    expect(rules(service)).toEqual(["beyond_reading"]);
    const other = bench();
    await other.program.signIn();
    await other.program.page();
    other.service.planLive(other.program.connection, { lateBy: 100 });
    other.store(1);
    const { mailboxes } = other.service.moment();
    other.service.restore({ mailboxes }, { mailboxes: "mailbox-2" });
    await other.program.page();
    await other.pass(100);
    await other.program.receipt({ mailbox_id: "mailbox-2" });
    expect(rules(other.service)).toEqual([]);
  });

  test("a receipt names the highest copy that the host has handled, whatever its place", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    await program.page();
    for (const n of [1, 3]) service.hostHandled(SESSION, digest(n));
    const handled = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    await program.receipt({ place: at(1, 2), handled });
    expect(rules(service)).toEqual(["handled_lower"]);
  });

  test("a receipt does not have to name what only the page of a read from before the last sign-in brought", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    const { log, records } = service.moment();
    store(2);
    await program.page();
    for (const n of [1, 2]) service.hostHandled(SESSION, digest(n));
    service.plan("mail", { request: { lateBy: 50 } });
    program.send("mail", program.mailBody({ after: 2 }));
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    service.copyAgain(SESSION, digest(1));
    await program.list();
    await program.stored({ whole: true, add: [A] });
    await pass(50);
    service.settings.pageSize = 2;
    expect((await program.page()).more).toBe(true);
    const handled = { log_id: "log-1", log_seq: 3n, message_id: digest(2) };
    await program.receipt({ log_id: "log-2", handled });
    expect(rules(service)).toEqual([]);
    await program.page({ after: 2 });
    await program.receipt({ log_id: "log-2", handled });
    expect(rules(service)).toEqual(["handled_lower"]);
  });

  test("a receipt may use the page of a read that was open at the last sign-in", async () => {
    const { service, program, store, pass } = bench();
    const { log, records } = service.moment();
    await program.signIn();
    store(1);
    service.plan("mail", { request: { lateBy: 50 } });
    program.send("mail", program.mailBody());
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    expect(await program.list()).toMatchObject({ status: "no_list" });
    await program.stored({ whole: true, add: [A] });
    await pass(50);
    service.hostHandled(SESSION, digest(1));
    await program.receipt({ log_id: "log-2", place: at(1, 2) });
    expect(rules(service)).toEqual([]);
  });

  test("a live copy of a restored mailbox ends the wait that a page of the one before named", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    const { mailboxes } = service.moment();
    service.hold(1n, 30_000);
    expect(await program.page()).toMatchObject({ retry_after_ms: 30_000 });
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" });
    store(2);
    await pass(0);
    await program.page();
    expect(rules(service)).toEqual([]);
  });

  test("the page of an older read that comes after a newer one leaves nothing to be read", async () => {
    const { service, program, store, pass } = bench();
    const { pageSize } = service.settings;
    await program.signIn();
    for (const n of [1, 2]) store(n);
    service.settings.pageSize = 1;
    service.plan("mail", { answer: { lateBy: 6_000 } });
    program.send("mail", program.mailBody());
    await pass(5_000);
    service.settings.pageSize = pageSize;
    expect((await program.page()).more).toBe(false);
    await pass(1_000);
    store(3);
    await pass(0);
    for (const n of [1, 2, 3]) service.hostHandled(SESSION, digest(n));
    await program.receipt({ place: at(3, 4) });
    expect(rules(service)).toEqual([]);
  });

  test("an old page that names a mailbox from before a restore changes nothing", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    const { mailboxes } = service.moment();
    service.plan("mail", { answer: { lateBy: 6_000 } });
    program.send("mail", program.mailBody());
    await pass(5_000);
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" });
    store(2);
    await pass(0);
    await program.page();
    await pass(1_000);
    for (const n of [1, 2]) service.hostHandled(SESSION, digest(n));
    await program.receipt({ mailbox_id: "mailbox-2", place: at(2, 3) });
    expect(rules(service)).toEqual([]);
  });

  test("a live copy without `Nats-Stream`, or with a full row at the host, does not extend the reading", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    await program.page();
    service.planLive(program.connection, { headers: { "Nats-Stream": null } });
    store(1);
    await pass(0);
    await program.page({ after: 1 });
    expect(rules(service)).toEqual(["beyond_reading"]);
    const other = bench();
    await other.program.signIn();
    for (let n = 1; n <= 16; n += 1) {
      other.store(n);
      other.service.hostHas(SESSION, digest(n));
    }
    await other.program.page();
    other.store(17);
    await other.pass(0);
    await other.program.page({ after: 17 });
    expect(rules(other.service)).toEqual(["beyond_reading"]);
  });

  test("a last handled copy that the mailbox has no more is right", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    const { mailboxes } = service.moment();
    store(2);
    await program.page();
    for (const n of [1, 2]) service.hostHandled(SESSION, digest(n));
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" });
    await program.page();
    const handled = { log_id: "log-1", log_seq: 3n, message_id: digest(2) };
    await program.receipt({ mailbox_id: "mailbox-2", handled });
    expect(rules(service)).toEqual([]);
  });

  test("a receipt does not have to name a handled copy that the present rights hide", async () => {
    const { service, clock, program, store } = bench();
    const base = await program.signIn();
    for (const n of [1, 2]) store(n);
    await program.page();
    for (const n of [1, 2]) service.hostHandled(SESSION, digest(n));
    const shrunk = new Program(service, clock, program.name, rightsTo());
    await shrunk.stored({ start: false, base });
    await shrunk.page();
    const handled = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    await shrunk.receipt({ place: at(2, 3), handled });
    expect(rules(service)).toEqual([]);
  });

  test("the second answer to one call leaves a newer call of its kind under way", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    service.plan("mail", { request: { twiceBy: 100 } }, { request: { lateBy: 500 } });
    program.send("mail", program.mailBody());
    await pass(10);
    program.send("mail", program.mailBody());
    await pass(91);
    program.send("mail", program.mailBody());
    expect(rules(service)).toEqual(["one_at_a_time"]);
  });
});
