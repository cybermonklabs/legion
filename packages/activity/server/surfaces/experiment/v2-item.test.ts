import { expect, test } from "bun:test";
import { experimentItemSchema } from "../../../shared/experiment-api";
import { exactWindow } from "../../v2-query";
import { exactMs, type ItemFacts, itemAnswer, type SessionFacts, type SplitFacts } from "./v2-item";

const hour = 3_600_000;
const window = exactWindow().decode(
  "",
  new URLSearchParams({ from: "2026-12-26T19:09:00Z", to: "2026-12-27T01:09:00Z" })
);
const nineteen = Date.parse("2026-12-26T19:00:00Z");

const knownParts = {
  work: 7_200_000,
  waiting: 600_000,
  stalled: 0,
  interrupted: 0,
  outside_classifier: 0,
  residual_gap: 0,
  unknown: 0,
};
const laterParts = [
  "build_wait",
  "ci_wait",
  "merge_queue_wait",
  "person_wait",
  "refused_model_call",
  "failed_model_request",
  "agent_wait",
  "command_wait",
  "idle",
  "interrupted_other",
  "cause_unknown",
] as const;
const netModel = "session hours give no model time net of failed requests";
const toolWork = "session hours give no tool work by class";

function split(work = knownParts.work): SplitFacts {
  return {
    parts: {
      ...knownParts,
      work,
      model_work: null,
      failed_request_in_model: null,
      ...Object.fromEntries(laterParts.map((part) => [part, null])),
    } as SplitFacts["parts"],
    parts_unknown: [
      { part: "model_work", reason: netModel },
      { part: "failed_request_in_model", reason: netModel },
      ...laterParts.map((part) => ({ part, reason: "causes are not read" })),
    ],
    parts_may_include: [],
  };
}

const tools = {
  tools: [{ class: "bash", ms: 5_000, work_ms: null, starts: 3 }],
  tools_unknown: null,
  tools_work_unknown: toolWork,
};

function session(id: string, role: string, work: number, rows: number[] | null): SessionFacts {
  return {
    host: "box-1",
    session_id: id,
    role,
    issue_key: "ACME-1",
    started_at: "2026-12-26T18:00:00Z",
    ended_at: null,
    hours:
      rows === null
        ? { rows: null, reason: "no hour of this session is published" }
        : { rows, reason: null },
    open_ms: { value: 3_600_000, reason: null },
    ...split(work),
    states: { model: work },
    ...tools,
    calls: { model_calls: 4, unpriced: 0, reason: null },
    usd: { value: 0.12345674, reason: null },
  };
}

/** A grader count from `start` to `end`, from a standing reading before the window. */
const graded = (start: number, end: number) => ({
  start,
  end,
  added: end - start,
  from: "2026-12-26T10:00:00.000Z",
  through: "2026-12-26T20:00:00.000Z",
  covers_window: true,
  total: null,
  reason: null,
});

function facts(sessions: SessionFacts[], change: Partial<ItemFacts> = {}): ItemFacts {
  const roles = [...new Set(sessions.map((row) => row.role))];
  return {
    experiment: "exp-a",
    label: "experiment:exp-a",
    window,
    read: {
      sessions,
      roles: roles.map((role) => ({
        role,
        sessions: sessions.filter((row) => row.role === role).length,
        sessions_unknown: null,
        ...split(),
        states: { model: 1 },
        ...tools,
        calls: { model_calls: 4, unpriced: 1, reason: null },
        usd: { value: 1.0000025, reason: null },
        unmeasured: 0,
      })),
      total: { ...split(), ...tools, open_ms: { value: 7_200_000, reason: null }, unmeasured: 0 },
    },
    cost: {
      usd: { value: 0.12345674, reason: null },
      calls: { model_calls: 8, unpriced: 1, uncosted: 0, reason: null },
    },
    others: {
      hosts: ["box-1"],
      sessions: { value: 2, reason: null },
      usd: { value: 0.0000005, reason: null },
      ...tools,
    },
    merged_pulls: { repositories: ["acme/exp-a"], merges: 3, reason: null, days: [], pulls: [] },
    proofs: { points: graded(10, 12), functions: { ...graded(40, 44), linked: 1, unmeasured: 6 } },
    grades: { measures: [], reason: "grades are not read" },
    record: null,
    sources: Object.fromEntries(
      ["sessions", "calls", "merges", "grades", "record"].map((name) => [
        name,
        { observed_at: null, version: null, published_at: null, reason: `${name} not read` },
      ])
    ) as ItemFacts["sources"],
    notes: [],
    ...change,
  };
}

/** The answer as a client reads it from the wire. */
function parsed(answer: unknown) {
  const result = experimentItemSchema.safeParse(JSON.parse(JSON.stringify(answer)));
  if (!result.success) throw new Error(JSON.stringify(result.error.issues, null, 1));
  return result.data;
}

test("a failed read of the sessions gives null counts with its reason, no roles, and a valid answer", () => {
  const answer = parsed(
    itemAnswer(facts([], { read: { reason: "the store refused the read (code 241)" } }), [
      "sessions",
    ])
  );
  expect(answer.total).toMatchObject({
    sessions: null,
    sessions_unknown: "the store refused the read (code 241)",
    hours: null,
    hours_unknown: "the store refused the read (code 241)",
    unmeasured: null,
  });
  expect(answer.total.parts.work).toBeNull();
  expect(answer.roles).toEqual([]);
  expect(answer.sessions).toEqual([]);
  for (const kind of ["points", "functions"] as const)
    expect(answer.per_proof[kind]).toMatchObject({
      work_ms: null,
      work_ms_reason: "the store refused the read (code 241)",
    });
});

test("a proved read with no session counts 0 sessions, hours and unmeasured sessions with no reason, and no roles", () => {
  const read = facts([session("s1", "prover", 10, [nineteen])]);
  if ("sessions" in read.read) read.read.sessions = [];
  const answer = parsed(itemAnswer(read, []));
  expect(answer.total).toMatchObject({
    sessions: 0,
    sessions_unknown: null,
    hours: 0,
    hours_unknown: null,
    unmeasured: 0,
  });
  expect(answer.roles).toEqual([]);
});

test("while membership is not proved, a read with no session gives null counts and hours with the gate's reason, never 0", () => {
  const notProved = "fixture cause: the membership records are not shown complete";
  const read = { ...facts([session("s1", "prover", 10, [nineteen])]), notProved };
  if ("sessions" in read.read) read.read.sessions = [];
  const answer = parsed(itemAnswer(read, []));
  expect(answer.total).toMatchObject({
    sessions: null,
    sessions_unknown: notProved,
    hours: null,
    hours_unknown: notProved,
    unmeasured: null,
  });
});

test("a role whose count depends on an uncertain session keeps its row, with a null count and the reason", () => {
  const read = facts([
    session("s1", "prover", 10, [nineteen]),
    session("s2", "reviewer", 5, [nineteen]),
  ]);
  const uncertain = {
    reason: "tie_uncertain",
    detail: "box-1/s3 is tied to ACME-1, and the tie is not confirmed.",
  };
  if ("roles" in read.read)
    read.read.roles = read.read.roles.map((role) =>
      role.role === "reviewer" ? { ...role, sessions: null, sessions_unknown: uncertain } : role
    );
  const answer = parsed(itemAnswer(read, []));
  expect(
    answer.roles.map(({ role, sessions, sessions_unknown }) => [role, sessions, sessions_unknown])
  ).toEqual([
    ["prover", 1, null],
    ["reviewer", null, uncertain],
  ]);
  // The total counts the same uncertain session, so it is not known either.
  expect([answer.total.sessions, answer.total.sessions_unknown]).toEqual([null, uncertain.detail]);
});

test("a duration is the exact decimal of its nanoseconds, in milliseconds", () => {
  for (const [ns, decimal] of [
    [1n, "0.000001"],
    [999_999n, "0.999999"],
    [1_000_000n, "1"],
    [13_860_000_000_001n, "13860000.000001"],
    [345_600_000_000_000n, "345600000"],
    // A double has no number for this decimal: the nearest is 8589934592.000002.
    [8_589_934_592_000_001n, "8589934592.000001"],
  ] as const)
    expect([ns, JSON.stringify(exactMs(ns))]).toEqual([ns, decimal]);
});

test("per_proof divides the exact work in nanoseconds and rounds down", () => {
  // 2^34 ms and 999999 ns: the double nearest that work is 2^34 + 1 ms.
  const work = exactMs(17_179_869_184_999_999n);
  const read = facts([session("s1", "prover", 10, [nineteen])]);
  if ("reason" in read.read) throw new Error("the facts read the sessions");
  read.read.total.parts.work = work;
  read.proofs = { ...read.proofs, points: graded(0, 1) };
  expect(parsed(itemAnswer(read, [])).per_proof.points.work_ms).toBe(17_179_869_184);
  read.proofs = { ...read.proofs, points: graded(0, 3) };
  expect(parsed(itemAnswer(read, [])).per_proof.points.work_ms).toBe(5_726_623_061);
});

test("hours counts the published rows that intersect the window, per session, role and total", () => {
  const answer = parsed(
    itemAnswer(
      facts([
        // 18:00 ends before 19:09; 19:00 and 01:00 overlap the window's edges.
        session("s1", "prover", 10, [nineteen - hour, nineteen, nineteen + 6 * hour]),
        session("s2", "prover", 20, [nineteen + hour]),
        session("s3", "reviewer", 30, [nineteen + 7 * hour]),
      ]),
      ["sessions"]
    )
  );
  expect(answer.sessions?.map(({ session_id, hours }) => [session_id, hours])).toEqual([
    ["s1", 2],
    ["s2", 1],
    ["s3", 0],
  ]);
  expect(
    answer.roles.map(({ role, hours, hours_unknown }) => [role, hours, hours_unknown])
  ).toEqual([
    ["prover", 3, null],
    ["reviewer", 0, null],
  ]);
  expect([answer.total.hours, answer.total.hours_unknown]).toEqual([3, null]);
});

test("a session with no published hour has null hours, and so do its role and the total", () => {
  const answer = parsed(
    itemAnswer(
      facts([session("s1", "prover", 10, null), session("s2", "reviewer", 20, [nineteen])]),
      ["sessions"]
    )
  );
  expect(answer.sessions?.[0]).toMatchObject({
    hours: null,
    hours_unknown: "no hour of this session is published",
  });
  expect(answer.roles.map(({ role, hours }) => [role, hours])).toEqual([
    ["prover", null],
    ["reviewer", 1],
  ]);
  expect(answer.roles[0]?.hours_unknown).toBe("no hour of this session is published");
  expect(answer.total).toMatchObject({ sessions: 2, hours: null });
});

test("include=sessions adds the session rows and changes nothing else", () => {
  const read = facts([session("s1", "prover", 10, [nineteen]), session("s2", "prover", 5, [])]);
  const withRows = parsed(itemAnswer(read, ["sessions"]));
  const without = parsed(itemAnswer(read, []));
  expect(without).not.toHaveProperty("sessions");
  expect(withRows.sessions?.map(({ session_id }) => session_id)).toEqual(["s1", "s2"]);
  const { sessions: _, ...rest } = withRows;
  expect(rest).toEqual(without);
});

test("each USD value is sent at 6 places, and per_proof divides the sent cost and work by each grader count's added", () => {
  const answer = parsed(itemAnswer(facts([session("s1", "prover", 10, [nineteen])]), []));
  expect(answer.cost.usd).toBe(0.123457);
  expect(answer.roles[0]?.usd).toBe(1.000003);
  expect(answer.roles[0]?.top[0]?.usd).toBe(0.123457);
  expect(answer.others.usd).toBe(0.000001);
  expect(answer.per_proof).toEqual({
    points: { work_ms: 3_600_000, work_ms_reason: null, usd: 0.061729, usd_reason: null, added: 2 },
    functions: {
      work_ms: 1_800_000,
      work_ms_reason: null,
      usd: 0.030864,
      usd_reason: null,
      added: 4,
    },
  });
});

test("a role's top holds its 8 sessions with the most work, then the lower session ID", () => {
  const works = [5, 9, 9, 1, 7, 3, 8, 2, 6];
  const answer = parsed(
    itemAnswer(facts(works.map((work, i) => session(`s${i}`, "prover", work, [nineteen]))), [])
  );
  expect(answer.roles[0]?.top.map(({ session_id }) => session_id)).toEqual([
    "s1",
    "s2",
    "s6",
    "s4",
    "s8",
    "s0",
    "s5",
    "s7",
  ]);
});

test("unknown call counts are null together with their reason", () => {
  const unread = session("s1", "prover", 10, [nineteen]);
  unread.calls = { reason: "no hour of this session is published" };
  const answer = parsed(
    itemAnswer(
      facts([unread], {
        cost: {
          usd: { value: null, reason: "calls not read" },
          calls: { reason: "calls not read" },
        },
      }),
      ["sessions"]
    )
  );
  expect(answer.sessions?.[0]).toMatchObject({
    model_calls: null,
    unpriced: null,
    calls_unknown: "no hour of this session is published",
  });
  expect(answer.cost).toEqual({
    usd: null,
    usd_unknown: "calls not read",
    model_calls: null,
    unpriced: null,
    uncosted: null,
    calls_unknown: "calls not read",
  });
  for (const kind of ["points", "functions"] as const)
    expect(answer.per_proof[kind]).toMatchObject({ usd: null, usd_reason: "calls not read" });
});
