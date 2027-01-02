import type {
  ActivityIssueRow,
  ActivityStuckAnswer,
  StuckActor,
  StuckLine,
  StuckWait,
} from "./stuck-answer";

export const STUCK_AS_OF = "2027-01-02T05:42:00Z";

export const STUCK_WINDOW = { from: "2026-12-26T05:42:00Z", to: "2027-01-02T05:42:00Z" };

const AT = Date.parse(STUCK_AS_OF);

function ago(hours: number): string {
  return new Date(AT - hours * 3_600_000).toISOString();
}

const SESSIONS = [
  "01JQ8Z3M7K9P2R4T6V8X0Y2A4C",
  "01JQ8Z3M7K9P2R4T6V8X0Y2B5D",
  "01JQ8Z3M7K9P2R4T6V8X0Y2C6E",
  "01JQ8Z3M7K9P2R4T6V8X0Y2D7F",
];

const PEOPLE = [
  { login: "dana-okafor", name: "Dana Okafor" },
  { login: "mkoenig", name: "Martin Koenig" },
  { login: "s-patel", name: "Sana Patel" },
  { login: "l-fontaine", name: "Luc Fontaine" },
];

function person(index: number): StuckActor {
  const who = PEOPLE[index % PEOPLE.length] ?? PEOPLE[0];
  return {
    basis: null,
    kind: "person",
    label: who?.name ?? "Dana Okafor",
    login: who?.login ?? "dana-okafor",
    reason: null,
    session: null,
    url: null,
  };
}

function agent(index: number, title: string): StuckActor {
  return {
    basis: null,
    kind: "session",
    label: title,
    login: null,
    reason: null,
    session: SESSIONS[index % SESSIONS.length] ?? SESSIONS[0] ?? "",
    url: null,
  };
}

const NOBODY: StuckActor = {
  basis: null,
  kind: "none",
  label: null,
  login: null,
  reason: null,
  session: null,
  url: null,
};

const MERGE_QUEUE: StuckActor = {
  basis: null,
  kind: "merge_queue",
  label: "Merge queue",
  login: null,
  reason: null,
  session: null,
  url: "https://github.com/theorem/legion/queue/main",
};

function wait(parts: Partial<StuckWait> & Pick<StuckWait, "kind" | "label">): StuckWait {
  return {
    ask: null,
    issue: null,
    reason: null,
    session: null,
    since: ago(6),
    since_basis: null,
    since_unknown: null,
    url: null,
    ...parts,
  };
}

function line(waits: StuckWait, actor: StuckActor, parts: Partial<StuckLine> = {}): StuckLine {
  return {
    blocked_by: null,
    last_moved_at: waits.since ?? ago(8),
    last_moved_by: "",
    last_moved_reason: null,
    next_actor: actor,
    waits_on: waits,
    ...parts,
  };
}

const TITLES = [
  "Keep failed runs in the grading image",
  "Move the stuck list into Dispatch",
  "Seed the activity reader from the schema",
  "Cut the window to seven days",
  "Answer the merge queue's webhook",
  "Drop the duplicate session rows",
  "Read the pull requests of a project once",
  "Name the agent that holds a claim",
  "Shrink the first load of the issue page",
  "Retry the broker's expired grants",
  "Close the asks of a finished issue",
  "Hold the lease while a pod restarts",
  "Count the merged pull requests of a day",
  "Trim the transcript store's old blobs",
  "Let a person clear an agent's claim",
  "Fix the flaky dispatch-web browser test",
  "Write the activity route's OpenAPI entry",
  "Report the spend of a single project",
  "Keep the sidebar's counts in one read",
  "Stop the daemon from reopening closed asks",
];

function title(index: number): string {
  return TITLES[index % TITLES.length] ?? TITLES[0] ?? "Work";
}

function issue(
  key: string,
  index: number,
  stuckLine: StuckLine,
  pulls: ActivityIssueRow["stuck"] extends infer _ ? never[] : never[] = []
): ActivityIssueRow {
  return {
    key,
    parent: null,
    state: "in_progress",
    stuck: { line: stuckLine, pulls },
    title: title(index),
  };
}

const ITEMS: ActivityIssueRow[] = [
  issue(
    "INFRA-9398",
    1,
    line(
      wait({
        ask: "8af1836c-7367-4dbf-a291-70ed2258c7a5",
        issue: "INFRA-9398",
        kind: "ask",
        label: "Answer to: Keep failed runs?",
        since: ago(52),
      }),
      person(0)
    )
  ),
  issue(
    "INFRA-9401",
    2,
    line(wait({ kind: "review", label: "Needs review", since: ago(41) }), person(1))
  ),
  issue(
    "INFRA-9412",
    3,
    line(
      wait({
        kind: "changes_requested",
        label: "Changes requested by dana-okafor",
        since: ago(30),
        url: "https://github.com/theorem/legion/pull/20902",
      }),
      person(0)
    )
  ),
  issue(
    "INFRA-9415",
    4,
    line(
      wait({
        kind: "agent",
        label: "Agent stopped",
        session: SESSIONS[0] ?? "",
        since: ago(9),
      }),
      agent(0, "stuck-list-worker")
    )
  ),
  issue(
    "INFRA-9418",
    5,
    line(
      wait({
        kind: "check",
        label: "unit tests failed",
        since: ago(15),
        url: "https://github.com/theorem/legion/pull/20881/checks",
      }),
      person(2)
    )
  ),
  issue(
    "INFRA-9421",
    6,
    line(wait({ kind: "queue", label: "In GitHub's merge queue", since: ago(3) }), MERGE_QUEUE)
  ),
  issue(
    "INFRA-9424",
    7,
    line(
      wait({ kind: "merge", label: "Approved, not in a merge queue", since: ago(74) }),
      person(3)
    )
  ),
  issue(
    "INFRA-9427",
    8,
    line(wait({ kind: "unclaimed", label: "Not claimed", since: ago(120) }), NOBODY)
  ),
  issue(
    "INFRA-9430",
    9,
    line(wait({ kind: "none", label: "No known wait", since: ago(200) }), NOBODY)
  ),
];

function blocked(key: string, index: number, blocks: string, hours: number): ActivityIssueRow {
  return issue(
    key,
    index,
    line(
      wait({ issue: blocks, kind: "blocker", label: `Blocked by ${blocks}`, since: ago(hours) }),
      index % 3 === 0 ? NOBODY : person(index)
    ) as StuckLine & { blocked_by: string }
  );
}

function withBlocker(row: ActivityIssueRow, blocks: string): ActivityIssueRow {
  const stuck = row.stuck;
  const held = stuck?.line as StuckLine;
  return {
    ...row,
    stuck: { line: { ...held, blocked_by: blocks }, pulls: stuck?.pulls ?? [] },
  };
}

const KINDS = [
  { kind: "ask", label: "Answer to: Drop the old rows?" },
  { kind: "review", label: "Needs review" },
  { kind: "changes_requested", label: "Changes requested by s-patel" },
  { kind: "agent", label: "Agent stopped" },
  { kind: "check", label: "unit tests failed" },
  { kind: "queue", label: "In GitHub's merge queue" },
  { kind: "merge", label: "Approved, not in a merge queue" },
  { kind: "unclaimed", label: "Not claimed" },
] as const;

for (let index = 0; index < 40; index += 1) {
  const shape = KINDS[index % KINDS.length] ?? KINDS[0];
  const hours = 2 + ((index * 7) % 180);
  const key = `INFRA-${9440 + index}`;
  const waits = wait({
    kind: shape.kind,
    label: shape.label,
    session: shape.kind === "agent" ? SESSIONS[index % SESSIONS.length] : null,
    since: ago(hours),
    ...(shape.kind === "ask"
      ? { ask: `0198b4f0-0000-7000-8000-0000000${String(index).padStart(5, "0")}`, issue: key }
      : {}),
    ...(shape.kind === "check" || shape.kind === "queue"
      ? { url: `https://github.com/theorem/legion/pull/${20800 + index}` }
      : {}),
  });
  const actor =
    shape.kind === "agent"
      ? agent(index, `worker-${index}`)
      : shape.kind === "queue"
        ? MERGE_QUEUE
        : shape.kind === "unclaimed"
          ? NOBODY
          : person(index);
  const row = issue(key, index, line(waits, actor));
  ITEMS.push(
    index % 9 === 4
      ? {
          ...row,
          stuck: {
            line: row.stuck?.line ?? null,
            pulls: [
              {
                issues: [key],
                line: line(
                  wait({
                    kind: "check",
                    label: "unit tests failed",
                    since: ago(hours - 1),
                    url: `https://github.com/theorem/legion/pull/${20800 + index}/checks`,
                  }),
                  person(index + 1)
                ),
                number: 20800 + index,
                repo: "theorem/legion",
                title: title(index + 3),
                url: `https://github.com/theorem/legion/pull/${20800 + index}`,
              },
            ],
          },
        }
      : row
  );
}

ITEMS.push(
  withBlocker(blocked("INFRA-9501", 11, "INFRA-9398", 33), "INFRA-9398"),
  withBlocker(blocked("INFRA-9502", 12, "INFRA-9501", 21), "INFRA-9501"),
  withBlocker(blocked("INFRA-9503", 13, "INFRA-9415", 12), "INFRA-9415"),
  withBlocker(blocked("INFRA-9504", 14, "INFRA-9999", 48), "INFRA-9999")
);

const COUNTS = {
  agents_at_work: 2,
  finished: 1,
  issues: ITEMS.length,
  merged: 2,
  pulls: 7,
};

export const STUCK_ANSWER: ActivityStuckAnswer = {
  items: ITEMS,
  limit: 200,
  offset: 0,
  stuck: {
    as_of: STUCK_AS_OF,
    counts: COUNTS,
    inactivity_ms: 7_200_000,
    lines: ITEMS.length + 5,
    notes: ["Envoy signs of life not read"],
  },
  telemetry: { note: null, state: "configured" },
  total: ITEMS.length,
  total_unknown: null,
  window: STUCK_WINDOW,
};

const FACTS = STUCK_ANSWER.stuck ?? {
  as_of: STUCK_AS_OF,
  counts: COUNTS,
  inactivity_ms: 7_200_000,
  lines: 0,
  notes: [],
};

export const ONE_STUCK: ActivityStuckAnswer = {
  ...STUCK_ANSWER,
  items: ITEMS.slice(0, 1),
  stuck: { ...FACTS, counts: { ...COUNTS, issues: 1 }, lines: 1 },
  total: 1,
};

export const NONE_STUCK: ActivityStuckAnswer = {
  ...STUCK_ANSWER,
  items: [],
  stuck: { ...FACTS, counts: { ...COUNTS, issues: 0 }, lines: 0 },
  total: 0,
};
