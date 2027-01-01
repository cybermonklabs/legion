import { describe, expect, test } from "bun:test";
import { issueRowsSchema } from "../../../shared/issue-rows";
import type { CommentText } from "./comments";
import type { IssueRecord } from "./dispatch";
import { type PullRecord, parsePull } from "./github";
import { checkSpans, issueRows } from "./rows";

const hour = 3_600_000;
const t0 = Date.UTC(2026, 0, 1);
const h = (hours: number) => t0 + hours * hour;
const iso = (hours: number) => new Date(h(hours)).toISOString();
const ref = (label: string) => ({ label, href: `https://dispatch.example.test/${label}` });

function issue(key: string, overrides: Partial<IssueRecord> = {}): IssueRecord {
  return {
    key,
    title: `Title of ${key}`,
    parent: null,
    assignee: null,
    status: "in_progress",
    createdAt: h(0),
    ref: ref(key),
    closes: [],
    statusChanges: [],
    asks: [],
    assignees: [],
    versions: [],
    approvals: [],
    comments: [],
    work: [],
    pulls: [],
    children: [],
    sessions: [],
    claims: [],
    ...overrides,
  };
}

const suite = (from: number, to: number, conclusion: string | null, status = "COMPLETED") => ({
  createdAt: iso(from),
  updatedAt: iso(to),
  status,
  conclusion,
  app: { slug: "github-actions" },
  workflowRun: null as {
    databaseId: number;
    runAttempt: number;
    workflow: { name: string };
  } | null,
});
const push = (oid: string, suites: ReturnType<typeof suite>[]) => ({
  commit: { oid, committedDate: iso(0), checkSuites: { totalCount: suites.length, nodes: suites } },
});
function pull(id: string, overrides: Record<string, unknown> = {}): PullRecord {
  return parsePull(id, {
    number: Number(id.split("#")[1]),
    title: `Change ${id}`,
    url: `https://github.com/${id.replace("#", "/pull/")}`,
    state: "MERGED",
    isDraft: false,
    createdAt: iso(0),
    mergedAt: iso(20),
    closedAt: iso(20),
    headRefName: `branch-${id.split("#")[1]}`,
    commits: { totalCount: 0, nodes: [] },
    timelineItems: { pageInfo: { hasNextPage: false }, nodes: [] },
    ...overrides,
  });
}
const text = (by: string, on: string, at: number, pulls: string[]): CommentText => ({
  id: `${by}-${at}`,
  issue: on,
  at: h(at),
  by,
  byKind: "session",
  ref: ref(`comment-${by}-${at}`),
  pulls,
  cites: [],
  words: "A comment.",
});
const link = (id: string) => ({ id, linkedAt: h(0), links: [{ from: h(0), to: null }] });
const wrote = (id: string, ...hours: number[]) => ({ id, times: hours.map(h) });

function tree() {
  const issues = new Map<string, IssueRecord>([
    [
      "DEMO-1",
      issue("DEMO-1", {
        children: ["DEMO-2", "DEMO-3", "DEMO-4"],
        pulls: [link("acme/app#7"), link("acme/app#9"), link("acme/app#30")],
        sessions: [
          wrote("00000000-0000-4000-8000-000000000001", 1, 5),
          wrote("00000000-0000-4000-8000-000000000004", 2),
          wrote("00000000-0000-4000-8000-000000000005", 3, 7),
          wrote("00000000-0000-4000-8000-000000000007", 1, 2, 3),
        ],
        artifacts: [
          { slug: "spec", title: "spec.md", at: h(0), ref: ref("spec"), by: null },
          {
            slug: "notes-md",
            title: "notes.md",
            at: h(5),
            ref: ref("notes"),
            by: {
              session: "00000000-0000-4000-8000-000000000001",
              host: "box-a",
              title: "Architect of DEMO-1",
            },
          },
        ],
      }),
    ],
    [
      "DEMO-2",
      issue("DEMO-2", {
        parent: "DEMO-1",
        pulls: [link("acme/app#8")],
        sessions: [wrote("00000000-0000-4000-8000-000000000003", 6)],
        claims: [
          {
            session: "00000000-0000-4000-8000-000000000003",
            from: h(6),
            to: null,
            ref: ref("claim"),
          },
        ],
        artifacts: [{ slug: "log-md", title: "log.md", at: h(7), ref: ref("log"), by: null }],
      }),
    ],
    [
      "DEMO-3",
      issue("DEMO-3", {
        parent: "DEMO-1",
        sessions: [wrote("00000000-0000-4000-8000-000000000002", 1, 2, 3)],
      }),
    ],
    [
      "DEMO-4",
      issue("DEMO-4", {
        parent: "DEMO-1",
        sessions: [
          wrote("00000000-0000-4000-8000-000000000006", 8),
          wrote("legion-daemon:DEMO", 8),
        ],
        artifacts: [
          {
            slug: "test-log-md",
            title: "test-log.md",
            at: h(8),
            ref: ref("test-log"),
            by: {
              session: "00000000-0000-4000-8000-000000000007",
              host: null,
              title: "Legion tester · DEMO-3",
            },
          },
          {
            slug: "arch-md",
            title: "arch.md",
            at: h(8),
            ref: ref("arch"),
            by: {
              session: "00000000-0000-4000-8000-000000000006",
              host: null,
              title: "Legion architect · DEMO-4",
            },
          },
        ],
      }),
    ],
  ]);
  const pulls = new Map<string, PullRecord>([
    [
      "acme/app#7",
      pull("acme/app#7", {
        commits: {
          totalCount: 2,
          nodes: [
            push("a1", [suite(1, 2, "FAILURE"), suite(1, 3, "SUCCESS")]),
            push("a2", [suite(4, 5, "SUCCESS"), suite(4, 4.5, "SKIPPED")]),
          ],
        },
      }),
    ],
    ["acme/app#8", pull("acme/app#8", { headRefName: "feat/b" })],
    ["acme/app#9", pull("acme/app#9")],
  ]);
  const tasks = [
    {
      key: "task-a",
      pulls: ["acme/app#7"],
      branches: ["feat/b"],
      issues: ["DEMO-3"],
      current: true,
    },
    { key: "task-b", pulls: ["acme/app#9"], branches: [], issues: [], current: true },
    // A task that names much of the tree takes nothing a narrower task names.
    {
      key: "task-all",
      pulls: ["acme/app#7", "acme/app#8", "acme/app#9", "acme/app#30"],
      branches: [],
      issues: ["DEMO-3"],
      current: false,
    },
  ];
  const texts = [
    text("00000000-0000-4000-8000-000000000001", "DEMO-1", 1, ["acme/app#9"]),
    text("00000000-0000-4000-8000-000000000001", "DEMO-1", 2, ["acme/app#9", "acme/app#7"]),
    text("00000000-0000-4000-8000-000000000004", "DEMO-1", 2, ["acme/app#20"]),
  ];
  const milestones = {
    asOf: iso(10),
    source: ref("milestones"),
    items: [
      {
        id: "m2",
        name: "Second",
        status: "done",
        startedAt: null,
        doneAt: iso(9),
        ref: { label: "#20", href: "https://github.com/acme/app/pull/20" },
      },
    ],
  };
  const deploys = [
    { program: "legion-linux", commit: "a".repeat(40), at: h(-5), href: "https://deploys/1" },
    { program: "legion-linux", commit: "b".repeat(40), at: h(9), href: "https://deploys/2" },
  ];
  return { issues, pulls, tasks, texts, milestones, deploys };
}

const build = (changes: Partial<Parameters<typeof issueRows>[0]> = {}) => {
  const { issues, pulls, tasks, texts, milestones, deploys } = tree();
  return issueRows({
    root: "DEMO-1",
    now: h(10),
    issues,
    pulls,
    texts,
    tasks,
    milestones,
    deploys,
    sessionLink: ({ id, host, issue: on, from, to }) =>
      `/timeline?from=${from}&to=${to}&issue=${on}&host=${host}&session=${id}`,
    ...changes,
  });
};

const s = (n: number) => `00000000-0000-4000-8000-00000000000${n}`;
const agentRow = (rows: ReturnType<typeof build>["rows"], key: string) => {
  const row = rows.find((item) => item.key === key);
  if (row?.kind !== "agent") throw new Error(`no agent row ${key}`);
  return row;
};
const record = (from: number, to: number, parent: string | null) => ({
  from: iso(from),
  to: iso(to),
  state: "unknown" as const,
  parent,
  basis: "record" as const,
});

describe("issueRows: agent sessions", () => {
  // Fails if a span goes to the wrong parent: a comment's pull requests, a task's issue, an issue
  // whose pull request is a task's branch, a milestone's change, a Legion title, or nothing.
  test("each span goes to the task its records touched most, else their issue, else a milestone, else the title's, else nothing", () => {
    const rows = build().rows.filter((row) => row.kind === "agent");
    expect(rows.map((row) => [row.key, row.spans])).toEqual([
      // A record on the root names nothing and joins the span; the tie at 2 h keeps task-b.
      [s(1), [record(1, 5, "task-b")]],
      [s(2), [record(1, 3, "task-a")]],
      [s(3), [record(6, 6, "task-a")]],
      [s(4), [record(2, 2, "m2")]],
      [s(5), [record(3, 7, null)]],
      [s(6), [record(8, 8, "DEMO-4")]],
      // Its records are on the root only; its Legion title names DEMO-3, task-a's issue.
      [s(7), [record(1, 3, "task-a")]],
    ]);
  });

  // Fails if a session's span keeps one parent after its records moved to another, or a record
  // that names nothing starts a span of its own.
  test("a session's records start a new span where they name another parent", () => {
    const { issues, texts } = tree();
    const on = (key: string, ...hours: number[]) => {
      const held = issues.get(key) as IssueRecord;
      issues.set(key, { ...held, sessions: [...held.sessions, wrote(s(8), ...hours)] });
    };
    on("DEMO-3", 1, 2);
    on("DEMO-4", 4);
    on("DEMO-1", 5);
    const rows = build({
      issues,
      texts: [...texts, text(s(8), "DEMO-1", 6, ["acme/app#9"])],
    }).rows;
    expect(agentRow(rows, s(8)).spans).toEqual([
      record(1, 2, "task-a"),
      record(4, 5, "DEMO-4"),
      record(6, 6, "task-b"),
    ]);
  });

  // Fails if a session with transcript spans shows record spans, a transcript span takes its
  // parent from outside its own time, or record spans claim a state other than unknown.
  test("transcript spans replace record spans and take their parent from the records in them", () => {
    const first = { from: iso(1), to: iso(2), state: "active" as const };
    const second = { from: iso(2), to: iso(3), state: "idle" as const };
    const late = { from: iso(9), to: null, state: "active" as const };
    const rows = build({ sessionSpans: new Map([[s(2), [first, second, late]]]) }).rows;
    expect(agentRow(rows, s(2)).spans).toEqual([
      { ...first, parent: "task-a", basis: "transcript" },
      { ...second, parent: "task-a", basis: "transcript" },
      // No record falls in it or in a record span at its start.
      { ...late, parent: null, basis: "transcript" },
    ]);
    expect(agentRow(rows, s(5)).spans).toEqual([record(3, 7, null)]);
  });

  // Fails if a link's window misses part of its row, is not whole hours, is empty for a session with
  // one record, ends before an open span's end (the read's time), or a session whose transcript
  // gave no span gets no window.
  test("a session's link opens a window of whole hours that holds every span of its row", () => {
    const window = (rows: ReturnType<typeof build>["rows"], key: string) => {
      const query = new URLSearchParams(agentRow(rows, key).link.split("?")[1]);
      return [query.get("from"), query.get("to")];
    };
    const records = build().rows;
    expect(window(records, s(1))).toEqual([iso(1), iso(5)]);
    expect(window(records, s(3))).toEqual([iso(6), iso(7)]);
    const transcripts = build({
      sessionSpans: new Map([
        [
          s(2),
          [
            { from: iso(1.5), to: iso(2.25), state: "active" as const },
            { from: iso(2.25), to: iso(2.5), state: "idle" as const },
          ],
        ],
        [s(3), [{ from: iso(4.5), to: null, state: "active" as const }]],
        [s(5), []],
      ]),
    }).rows;
    expect(window(transcripts, s(2))).toEqual([iso(1), iso(3)]);
    expect(window(transcripts, s(3))).toEqual([iso(4), iso(10)]);
    expect(window(transcripts, s(5))).toEqual([iso(3), iso(7)]);
  });

  // Fails if a role comes from a title that names none of the list, a session with a title is not
  // labelled by it, one without gets an invented label, or a service shows as an agent.
  test("a Legion title gives the session's role, else unknown; the label is the title or null; a service is no agent", () => {
    const result = build();
    expect(agentRow(result.rows, s(7))).toMatchObject({
      role: "test",
      label: "Legion tester · DEMO-3",
    });
    expect(agentRow(result.rows, s(6))).toMatchObject({
      role: "unknown",
      label: "Legion architect · DEMO-4",
    });
    expect(agentRow(result.rows, s(1))).toMatchObject({
      role: "unknown",
      label: "Architect of DEMO-1",
      link: `/timeline?from=${iso(1)}&to=${iso(5)}&issue=DEMO-1&host=box-a&session=${s(1)}`,
    });
    expect(agentRow(result.rows, s(2)).label).toBeNull();
    expect(result.rows.some((row) => row.key.startsWith("legion-daemon"))).toBe(false);
    expect(result.missing).toContainEqual({
      what: "1 services that wrote records",
      reason: "Not agent sessions, so no row: legion-daemon:DEMO.",
    });
  });

  // Fails if a role a daemon gave is not read, a title does not come first, or the role's record
  // does not tie the session to its issue.
  test("without a Legion title, the newest role a daemon gave the session is its role", () => {
    const { issues } = tree();
    const three = issues.get("DEMO-3") as IssueRecord;
    issues.set("DEMO-3", {
      ...three,
      roleHolders: [
        { session: s(5), role: "implementer", at: h(4) },
        { session: s(5), role: "reviewer", at: h(6) },
        { session: s(7), role: "implementer", at: h(2) },
      ],
    });
    const rows = build({ issues }).rows;
    expect(agentRow(rows, s(5))).toMatchObject({
      role: "review",
      spans: [record(3, 7, "task-a")],
    });
    const unread = "The roles Legion daemons gave sessions";
    expect(build({ issues }).missing.map((item) => item.what)).not.toContain(unread);
    // A read that kept no daemon role record on any issue says so.
    expect(build().missing.map((item) => item.what)).toContain(unread);
    // Its title names the tester role.
    expect(agentRow(rows, s(7)).role).toBe("test");
  });

  // Fails if hours come from record spans, idle time counts, or a session with one named span
  // counts as tied to nothing.
  test("the file counts sessions and spans tied to nothing, and hours only from transcripts", () => {
    const records = build();
    expect(records.attribution).toEqual({
      agent_sessions: 7,
      unattributed_sessions: 1,
      record_spans: 7,
      unattributed_record_spans: 1,
      transcript_spans: 0,
      rule: expect.any(String),
    });
    expect(records.missing.map((item) => item.what)).toEqual(
      expect.arrayContaining([
        "The parent of 1 agent sessions",
        "When 7 agent sessions were active or idle, and their hours",
        "Subagents",
      ])
    );
    const own = [
      { from: iso(1), to: iso(2), state: "active" as const },
      { from: iso(2), to: iso(3), state: "idle" as const },
    ];
    const transcripts = build({
      sessionSpans: new Map([[s(5), own]]),
      subagents: true,
    });
    expect(transcripts.attribution).toMatchObject({
      unattributed_sessions: 1,
      record_spans: 6,
      unattributed_record_spans: 0,
      transcript_spans: 2,
      active_hours: 1,
      unattributed_active_hours: 1,
    });
    expect(transcripts.missing.map((item) => item.what)).not.toContain("Subagents");
  });

  // Fails if a parent of the current plan gets a label, or a parent outside it does not.
  test("parents outside the current plan get their label once", () => {
    const { tasks } = tree();
    const result = build({
      tasks: tasks.map((task) => (task.key === "task-b" ? { ...task, current: false } : task)),
    });
    expect(result.parents).toEqual({
      "task-b": "task-b, a task of an earlier version of the plan",
      m2: "m2: Second",
      "DEMO-4": "DEMO-4: Title of DEMO-4",
    });
  });
});

describe("issueRows: checks, documents and deploys", () => {
  // Fails if a push's state, times or skipped suites are read wrong, or a push with no run shows.
  test("one span per push that ran checks: failed if any failed, else cancelled if any was, else passed", () => {
    const record = tree().pulls.get("acme/app#7") as PullRecord;
    const node = record.node;
    if (!node) throw new Error("no node");
    expect(checkSpans(record)).toEqual([
      { from: iso(1), to: iso(3), state: "fail", attempt: 1 },
      { from: iso(4), to: iso(5), state: "pass", attempt: 1 },
    ]);
    const other = {
      ...node,
      commits: {
        totalCount: 4,
        nodes: [
          push("c1", [suite(1, 2, "CANCELLED"), suite(1, 3, "SUCCESS")]),
          push("c2", [suite(2, 2, "SKIPPED")]),
          push("c3", [suite(6, 7, null, "IN_PROGRESS"), suite(6, 6.5, "SUCCESS")]),
          push("c4", [suite(8, 8, null, "QUEUED")]),
        ],
      },
    };
    expect(checkSpans({ ...record, node: { ...other, state: "OPEN" } })).toEqual([
      { from: iso(1), to: iso(3), state: "cancelled", attempt: 1 },
      { from: iso(6), to: null, state: "unknown", attempt: 1 },
    ]);
    // A closed pull request's suite that never finished ran no check the rows can show.
    expect(checkSpans({ ...record, node: other })).toEqual([
      { from: iso(1), to: iso(3), state: "cancelled", attempt: 1 },
      { from: iso(6), to: iso(6.5), state: "pass", attempt: 1 },
    ]);
  });

  // Fails if a check that starts after every earlier check of its push ended stretches their span
  // over the time between, or a check still running does not hold the later ones in its span.
  test("checks that start after every earlier check of the push ended open a span of their own", () => {
    const late = pull("acme/app#7", {
      commits: {
        totalCount: 1,
        nodes: [
          push("a1", [
            suite(1, 2, "SUCCESS"),
            suite(1.5, 3, "FAILURE"),
            suite(3, 4, "SUCCESS"),
            suite(30, 31, "SUCCESS"),
          ]),
        ],
      },
    });
    expect(checkSpans(late)).toEqual([
      { from: iso(1), to: iso(4), state: "fail", attempt: 1 },
      { from: iso(30), to: iso(31), state: "pass", attempt: 2 },
    ]);
    // Another app's suite, such as a gate open for days, is no CI run and joins no span.
    const gated = pull("acme/app#7", {
      commits: {
        totalCount: 1,
        nodes: [
          push("a1", [
            suite(1, 2, "SUCCESS"),
            { ...suite(1, 40, "SUCCESS"), app: { slug: "legion-envoy" } },
            suite(30, 31, "SUCCESS"),
          ]),
        ],
      },
    });
    expect(checkSpans(gated).map((span) => [span.from, span.to])).toEqual([
      [iso(1), iso(2)],
      [iso(30), iso(31)],
    ]);
    // Where the push's check runs were read, they give the times, not its suites.
    const job = (from: number, to: number, conclusion: string) => ({
      startedAt: iso(from),
      completedAt: iso(to),
      status: "completed",
      conclusion,
    });
    const long = pull("acme/app#7", {
      commits: { totalCount: 1, nodes: [push("a1", [suite(1, 50, "SUCCESS")])] },
    });
    expect(
      checkSpans({
        ...long,
        checkRuns: {
          a1: {
            readAt: iso(60),
            runs: [
              job(1, 2, "success"),
              job(1, 3, "failure"),
              job(5, 5, "skipped"),
              job(48, 50, "success"),
            ],
          },
        },
      })
    ).toEqual([
      { from: iso(1), to: iso(3), state: "fail", attempt: 1 },
      { from: iso(48), to: iso(50), state: "pass", attempt: 2 },
    ]);
    const running = pull("acme/app#7", {
      state: "OPEN",
      commits: {
        totalCount: 1,
        nodes: [push("a1", [suite(1, 2, null, "IN_PROGRESS"), suite(30, 31, "SUCCESS")])],
      },
    });
    expect(checkSpans(running)).toEqual([{ from: iso(1), to: null, state: "unknown", attempt: 1 }]);
  });

  // Fails if an attempt of a workflow run again on its push is not a span of its own, the first
  // attempt's span runs on to a later attempt, or a run again whose attempts were not read gives
  // the first attempt a length it does not know.
  test("each attempt of the checks is a span of its own; unread attempts end the first at the other checks' result", () => {
    const rerun = {
      ...suite(1, 9, "SUCCESS"),
      workflowRun: { databaseId: 41, runAttempt: 3, workflow: { name: "CI" } },
    };
    const base = pull("acme/app#7", {
      commits: { totalCount: 1, nodes: [push("a1", [rerun, suite(1, 2, "SUCCESS")])] },
    });
    const attempt = (number: number, from: number, to: number, conclusion: string | null) => ({
      attempt: number,
      startedAt: iso(from),
      updatedAt: iso(to),
      status: conclusion ? "completed" : "in_progress",
      conclusion,
    });
    const read = (...items: ReturnType<typeof attempt>[]) => ({
      attempts: { "41": { readAt: iso(10), attempts: items } },
    });
    expect(
      checkSpans({
        ...base,
        ...read(
          attempt(1, 1, 3, "failure"),
          attempt(2, 4, 5, "cancelled"),
          attempt(3, 6, 9, "success")
        ),
      })
    ).toEqual([
      { from: iso(1), to: iso(3), state: "fail", attempt: 1 },
      { from: iso(4), to: iso(5), state: "cancelled", attempt: 2 },
      { from: iso(6), to: iso(9), state: "pass", attempt: 3 },
    ]);
    // Without its attempts, the first ends at the other suite's result and says it ran again.
    expect(checkSpans(base)).toEqual([
      { from: iso(1), to: iso(2), state: "pass", attempt: 1, reran: true },
    ]);
    const alone = pull("acme/app#7", { commits: { totalCount: 1, nodes: [push("a1", [rerun])] } });
    expect(checkSpans(alone)).toEqual([
      { from: iso(1), to: iso(1), state: "unknown", attempt: 1, reran: true },
    ]);
    // A count of attempts that does not match the run's is not read.
    expect(checkSpans({ ...alone, ...read(attempt(1, 1, 3, "failure")) })).toEqual([
      { from: iso(1), to: iso(1), state: "unknown", attempt: 1, reran: true },
    ]);
    // An open pull request's last attempt still running has no end.
    const running = { ...rerun, status: "IN_PROGRESS", conclusion: null };
    const open = pull("acme/app#7", {
      state: "OPEN",
      commits: { totalCount: 1, nodes: [push("a1", [running])] },
    });
    expect(
      checkSpans({
        ...open,
        ...read(attempt(1, 1, 3, "failure"), attempt(2, 4, 5, "failure"), attempt(3, 6, 9, null)),
      })
    ).toEqual([
      { from: iso(1), to: iso(3), state: "fail", attempt: 1 },
      { from: iso(4), to: iso(5), state: "fail", attempt: 2 },
      { from: iso(6), to: null, state: "unknown", attempt: 3 },
    ]);
  });

  // Fails if a ci row lacks its repository and number, names the wrong parent, or a pull request
  // not read is not named as missing.
  test("a ci row per linked pull request read, under its task; one not read is missing", () => {
    const result = build();
    expect(result.rows.filter((row) => row.kind === "ci")).toEqual([
      {
        kind: "ci",
        key: "ci:acme/app#7",
        label: "app#7 checks",
        link: "https://github.com/acme/app/pull/7/checks",
        repo: "acme/app",
        number: 7,
        spans: [
          { from: iso(1), to: iso(3), state: "fail", attempt: 1, parent: "task-a" },
          { from: iso(4), to: iso(5), state: "pass", attempt: 1, parent: "task-a" },
        ],
      },
    ]);
    expect(result.missing).toContainEqual({
      what: "The checks of 1 linked pull requests",
      reason: "Their records were not read: acme/app#30.",
    });
  });

  // Fails if a document is not under its writer's span's parent or its issue's, or a deploy from
  // before the issue shows.
  test("documents go under their writer's span's parent or their issue's; deploys show from the issue's start", () => {
    const rows = build().rows;
    expect(
      rows.filter((row) => row.kind === "document").map((row) => [row.key, row.spans[0]?.parent])
    ).toEqual([
      ["DEMO-1/spec", null],
      ["DEMO-1/notes-md", "task-b"],
      ["DEMO-2/log-md", "task-a"],
      // Its writer's record span (1-3 h) does not hold 8 h: the issue's parent.
      ["DEMO-4/test-log-md", "DEMO-4"],
      ["DEMO-4/arch-md", "DEMO-4"],
    ]);
    expect(rows.filter((row) => row.kind === "deploy")).toEqual([
      {
        kind: "deploy",
        key: `legion-linux@${"b".repeat(12)}@${iso(9)}`,
        label: "legion-linux bbbbbbbb",
        link: "https://deploys/2",
        spans: [{ from: iso(9), to: iso(9), state: "installed", parent: null }],
      },
    ]);
  });

  // Fails if the output breaks the shape the chart reads.
  test("the file parses as the shape the chart reads, and unread comments and deploys say so", () => {
    const result = build({ texts: null, deploys: null });
    expect(issueRowsSchema.parse(result)).toEqual(result);
    expect(result.issue).toBe("DEMO-1");
    expect(result.as_of).toBe(iso(10));
    expect(result.missing.map((item) => item.what)).toEqual(
      expect.arrayContaining(["Comments", "Production deploys"])
    );
    // With no comment read, s1 has no pull request to go by.
    expect(agentRow(result.rows, s(1)).spans).toEqual([record(1, 5, null)]);
  });
});

describe("issueRows: what the read could not read, and where the records say a session ran", () => {
  // Fails if a session's host and title come only from a document it wrote: most sessions write
  // none, and their links then name no host and open nothing.
  test("a session's host and title come from its own events where no document gives them", () => {
    const { issues } = tree();
    const three = issues.get("DEMO-3") as IssueRecord;
    issues.set("DEMO-3", {
      ...three,
      sessions: [{ ...wrote(s(2), 1, 2, 3), host: "box-b", title: "Legion reviewer · DEMO-3" }],
    });
    const row = agentRow(build({ issues }).rows, s(2));
    expect(new URLSearchParams(row.link.split("?")[1]).get("host")).toBe("box-b");
    expect([row.label, row.role]).toEqual(["Legion reviewer · DEMO-3", "review"]);
    // The control: the same session without them has no host and no title.
    const bare = agentRow(build().rows, s(2));
    expect(new URLSearchParams(bare.link.split("?")[1]).get("host")).toBe("null");
    expect([bare.label, bare.role]).toEqual([null, "unknown"]);
  });

  // Fails if a role named like an object's own method gives that method: the file would not parse.
  test("a role such as constructor is no role", () => {
    const { issues } = tree();
    const three = issues.get("DEMO-3") as IssueRecord;
    issues.set("DEMO-3", {
      ...three,
      sessions: [{ ...wrote(s(2), 1, 2, 3), title: "Legion constructor · DEMO-3" }],
      roleHolders: [{ session: s(2), role: "toString", at: h(1) }],
    });
    const result = build({ issues });
    expect(agentRow(result.rows, s(2)).role).toBe("unknown");
    expect(issueRowsSchema.parse(result)).toEqual(result);
  });

  // Fails if an issue whose event log was not read loses its sessions with no word in missing.
  test("an issue whose event log was not read is named in missing", () => {
    const { issues } = tree();
    issues.set("DEMO-3", { ...(issues.get("DEMO-3") as IssueRecord), sessions: [], unread: "502" });
    const result = build({ issues });
    expect(result.missing).toContainEqual({
      what: "The records of 1 issues",
      reason:
        "Their event logs were not read, so their sessions' work on them is not in the rows: DEMO-3.",
    });
    // The control: read, it is not named.
    expect(JSON.stringify(build().missing)).not.toContain("event logs");
  });

  // Fails if a linked pull request whose check suites GitHub did not return shows no row and no
  // word: its checks would read as none. Also fails if one whose check runs were read in their
  // place, and so has its spans, is said to have none.
  test("a linked pull request whose check suites were not read is named in missing, unless its check runs were read", () => {
    const { pulls } = tree();
    const unread = pull("acme/app#9", {
      commits: {
        totalCount: 1,
        nodes: [{ commit: { oid: "c1", committedDate: iso(1), checkSuites: null } }],
      },
    });
    const missing = {
      what: "Some checks of 1 linked pull requests",
      reason:
        "GitHub did not return the check suites of some of their pushes, so those pushes have no span: acme/app#9.",
    };
    pulls.set("acme/app#9", { ...unread, suitesErrors: { c1: "Something went wrong." } });
    const result = build({ pulls });
    expect(result.rows.some((row) => row.key === "ci:acme/app#9")).toBe(false);
    expect(result.missing).toContainEqual(missing);
    expect(JSON.stringify(build().missing)).not.toContain("check suites of some");
    // Its check runs could not be read either: still named.
    pulls.set("acme/app#9", {
      ...unread,
      suitesErrors: { c1: "Something went wrong." },
      checkRuns: { c1: { readAt: iso(60), error: "HTTP 502" } },
    });
    expect(build({ pulls }).missing).toContainEqual(missing);
    // Its check runs were read in their place: the push has its span, and nothing is missing.
    const job = {
      startedAt: iso(1),
      completedAt: iso(2),
      status: "completed",
      conclusion: "success",
    };
    pulls.set("acme/app#9", {
      ...unread,
      suitesErrors: { c1: "Something went wrong." },
      checkRuns: { c1: { readAt: iso(60), runs: [job] } },
    });
    const read = build({ pulls });
    expect(read.rows.find((row) => row.key === "ci:acme/app#9")?.spans).toHaveLength(1);
    expect(JSON.stringify(read.missing)).not.toContain("check suites of some");
  });

  // Fails if a suite that ran again, whose attempts were not read, ends its span at its start, so
  // that a suite of the same push starting a second later opens a second span with attempt 2.
  test("a check whose end is not known ends no span: the push's later checks join it", () => {
    const rerun = {
      ...suite(1, 9, "SUCCESS"),
      workflowRun: { databaseId: 41, runAttempt: 2, workflow: { name: "CI" } },
    };
    const next = suite(1 + 1 / 3600, 2, "SUCCESS");
    const record = pull("acme/app#7", {
      commits: { totalCount: 1, nodes: [push("a1", [rerun, next])] },
    });
    expect(checkSpans(record)).toEqual([
      { from: iso(1), to: iso(2), state: "pass", attempt: 1, reran: true },
    ]);
    const { pulls } = tree();
    pulls.set("acme/app#7", record);
    const result = build({ pulls });
    // The count is of spans, and says so.
    expect(result.missing).toContainEqual({
      what: "When the first attempt ended in 1 check spans whose checks ran again",
      reason:
        "Their attempts were not read: each such span ends at the other checks' last result, or at its start, and says reran: true.",
    });
  });
});
