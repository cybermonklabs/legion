import { describe, expect, test } from "bun:test";
import { decodeSessionListAnswer } from "@legion/contracts/envoy-native";
import {
  A,
  B,
  bench,
  C,
  HOUR,
  lost,
  noList,
  openLost,
  Program,
  rightsTo,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";
import { taskSubagentAddress } from "../task-subagent-address";

describe("the list", () => {
  test("a resumed session without a list hears of one gap, and a new session of none", async () => {
    const fresh = bench();
    await fresh.program.signIn();
    expect((await fresh.program.page()).gaps).toEqual([]);
    const resumed = bench();
    await resumed.program.list();
    await resumed.program.stored({ whole: true, add: [A] });
    expect((await resumed.program.page()).gaps).toEqual([openLost(0)]);
  });

  test("`new_session` hides no store that was lost between the two calls", async () => {
    const { service, program } = bench();
    await program.list({ new_session: true });
    service.restore({ log: service.moment().log }, { log: "log-2" });
    await program.stored({ whole: true, new_session: true, add: [A] });
    expect((await program.page()).gaps).toEqual([lost(-144 * HOUR)]);
  });

  test("a change stands only on the list in force, and a second whole list is not merged", async () => {
    const { service, clock, program } = bench();
    const base = await program.signIn();
    const second = await program.stored({ start: false, base, add: [B] });
    expect(second).toMatchObject({
      list: { list_seq: 2n, list_id: "list-1", topics: [A, B] },
    });
    const newer = { status: "changed", list: { list_seq: 2n, topics: [A, B] } };
    expect(await program.list({ start: false, base, remove: [A] })).toMatchObject(newer);
    const other = new Program(service, clock, "program-2");
    expect(await other.list()).toMatchObject(newer);
    expect(await other.list({ whole: true, add: [C] })).toMatchObject(newer);
    expect(await other.stored({ base: second.list, remove: [A] })).toMatchObject({
      list: { list_seq: 3n, list_id: "list-2", topics: [B] },
    });
  });

  test("the same change twice: the second hears the state that it made", async () => {
    const { service, program, pass } = bench();
    const base = await program.signIn();
    service.plan("list", { request: { twiceBy: 100 } });
    program.send("list", program.listBody({ start: false, base, add: [B] }));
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
    const base = await program.signIn();
    service.topic(A, { leaves_out: ["direct_mail"] });
    service.topic(B, { refused: "a_later_word", instead: C });
    service.topic(C, { later: 30_000 });
    const open = "notifications.dispatch.ACME-4.>";
    expect(await program.stored({ start: false, base, add: [B, C, open] })).toMatchObject({
      list: { topics: [A, open], leaves_out: [{ topic: A, what: ["direct_mail"] }] },
      refused: [{ topic: B, reason: "a_later_word", instead: C }],
      later: { topics: [C], retry_after_ms: 30_000 },
    });
  });

  test.each(["", "ACME.", "_.", "*."])(
    "own names in the form notifications.agent.%s<name> are left out without a word, and what is no topic or another's is refused",
    async (project) => {
      const { program } = bench();
      const [own = [], others = []] = [SESSION, "another-session"].map((session) =>
        [session, taskSubagentAddress(session, "child")].map(
          (address) => `notifications.agent.${project}${address}`
        )
      );
      const add = [...own, ...others, "notifications.role.reviewer", "not a topic", A];
      await program.list({ new_session: true });
      expect(await program.stored({ whole: true, new_session: true, add })).toMatchObject({
        list: { topics: [A] },
        refused: [
          ...others.map((topic) => ({ topic, reason: "name_of_another_session" })),
          { topic: "notifications.role.reviewer", reason: "private_lane" },
          { topic: "not a topic", reason: "not_a_topic" },
        ],
      });
    }
  );

  test("a session's own lanes are left out without a word, and those of another one are refused", async () => {
    const { program } = bench();
    const [own = [], others = []] = [SESSION, "another-session"].map((session) => [
      `notifications.dispatch.agent.ACME.${session}`,
      `notifications.dispatch.agent.*.${session}`,
      `notifications.envoy.notice._.${session}`,
      `notifications.envoy.brokerwake.${session}`,
      `notifications.github._._.merge_state.${session}.acme.widgets.7`,
      `notifications.github._._.merge_state.${session}.>`,
    ]);
    await program.list({ new_session: true });
    const add = [...own, ...others, A];
    expect(await program.stored({ whole: true, new_session: true, add })).toMatchObject({
      list: { topics: [A] },
      refused: others.map((topic) => ({ topic, reason: "private_lane" })),
    });
  });

  test.each(["*", ">", "*.*", "*.>"])(
    "notifications.agent.%s names nobody and is refused",
    async (names) => {
      const { program } = bench();
      const add = [`notifications.agent.${names}`];
      await program.list({ new_session: true });
      expect(await program.stored({ whole: true, new_session: true, add })).toMatchObject({
        list: { topics: [] },
        refused: add.map((topic) => ({ topic, reason: "private_lane" })),
      });
    }
  );

  test("a topic of a whole list that had to wait brings a gap since that list once it is taken", async () => {
    const { service, program, pass } = bench();
    service.topic(B, { later: 30_000 });
    await program.list();
    const { list: base } = await program.stored({ whole: true, add: [A, B] });
    const { gaps } = await program.page();
    await program.receipt({ gaps });
    await pass(30_000);
    service.topic(B);
    await program.stored({ start: false, base, add: [B] });
    expect((await program.page()).gaps).toEqual([lost(0)]);
  });

  test("a change beyond 64,000 bytes changes nothing, and a whole list takes what fits, in order", async () => {
    const { service, program } = bench();
    const many = Array.from(
      { length: 700 },
      (_, n) => `notifications.dispatch.${n}.${"x".repeat(70)}`
    );
    const base = await program.signIn();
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

  test("the topics of a list and those taken off it have 64,000 bytes together, and nothing else counts", async () => {
    const { service, program } = bench();
    const long = (length: number) => "notifications.dispatch.".padEnd(length, "x");
    await program.signIn();
    service.topic(A, { refused: "a_word_of_the_service" });
    await program.known();
    const change = { start: false, base: service.list(SESSION) };
    const free = 64_000 - JSON.stringify([A, ""]).length;
    expect(await program.list({ ...change, add: [long(free + 1)] })).toEqual({
      code: "list_too_large",
    });
    const { list } = await program.stored({ ...change, add: [long(free)] });
    expect(list.topics).toEqual([long(free)]);
  });

  test.each(["add", "remove", "saved"] as const)(
    "one oversized %s array refuses a non-whole call without a write",
    async (field) => {
      const { service, program } = bench();
      const base = await program.signIn();
      const names = Array.from(
        { length: 70 },
        (_, n) => `notifications.dispatch.${n}-${"x".repeat(1_000)}`
      );
      const before = service.moment();
      expect(await program.list({ start: false, base, [field]: names })).toEqual({
        code: "list_too_large",
      });
      expect(service.moment().log).toEqual(before.log);
    }
  );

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
    expect(await program.list({ base: list })).toEqual(noList(3));
    await program.stored({ whole: true, base: list, add: [B] });
    expect(await program.page()).toMatchObject({ gaps: [], copies: [{ seq: 1n }] });
  });

  test("a presence that cannot be written leaves the list unchanged", async () => {
    const { service, program } = bench();
    const base = await program.signIn();
    service.settings.canWritePresence = false;
    expect(await program.list({ base, add: [B] })).toEqual(TRY_AGAIN);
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
    const base = await program.signIn();
    expect(await program.stored({ base, replaces: ["an-earlier-session"] })).toEqual(
      expect.objectContaining({
        replaced: new Map([["an-earlier-session", { status: "unknown" }]]),
      })
    );
    expect((await program.list({ replaces: [] })) as object).not.toHaveProperty("replaced");
  });

  test("changed names the stored list's rights rather than the asking program's rights", async () => {
    const { service, clock, program } = bench();
    const first = await program.signIn();
    const wider = new Program(service, clock, "program-2", rightsTo("ACME", "OTHER"));
    expect(await wider.list()).toMatchObject({
      status: "changed",
      context_id: program.context,
      list: { list_seq: 1n, topics: [A] },
    });
    await wider.stored({ base: first });
    expect(await program.list({ start: false, base: first })).toMatchObject({
      status: "changed",
      context_id: wider.context,
      list: { list_seq: 2n, topics: [A] },
    });
  });
});
describe("the list's implausible base", () => {
  test("exactly a million above the known list still counts, but one more counts as null", async () => {
    const { service, program } = bench();
    await program.signIn();
    expect(
      await program.list({
        start: false,
        base: { log_id: "log-1", list_seq: 1_000_001n, write: "f".repeat(32) },
      })
    ).toEqual(noList(1));
    const other = bench();
    await other.program.signIn();
    expect(
      await other.program.list({
        start: false,
        base: { log_id: "log-1", list_seq: 1_000_002n, write: "f".repeat(32) },
      })
    ).toMatchObject({
      status: "changed",
      list: { log_id: "log-1", list_seq: 1n, topics: [A] },
    });
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
    expect(other.service.gaps(SESSION)).toEqual([]);
  });

  test("a list that is lost joins the open gap, under a new name", async () => {
    const { service, program } = bench();
    await program.signIn();
    service.growLog(2n);
    expect(
      await program.list({ base: { log_id: "log-1", list_seq: 2n, write: "f".repeat(32) } })
    ).toEqual(noList(1));
    service.growLog(3n);
    expect(
      await program.list({ base: { log_id: "log-1", list_seq: 3n, write: "e".repeat(32) } })
    ).toEqual(noList(1));
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
  });
});
