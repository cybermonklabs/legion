import type {
  PageOfIssuePullRequestV2,
  PageOfIssueRow,
  StuckLine,
} from "@legion/contracts/dispatch-api-v2";

import type {
  ActivityWindow,
  IssueSessions,
  RoleSession,
  SessionAgent,
  SessionDetail,
  SessionToolCall,
  TimeByState,
  TimelineBucket,
  TimelineMark,
} from "./activity-contract";

export const FIXTURE_ISSUE = "INFRA-9412";

export const FIXTURE_PROJECT = "INFRA";

export const FIXTURE_TITLE = "Move grading jobs onto the Kueue cluster queue";

export const FIXTURE_PULL = { number: 22688, repo: "cybermonklabs/legion" } as const;

const MINUTE = 60_000;

type Run = readonly [fromMinAgo: number, toMinAgo: number];

interface FixtureCall {
  readonly at: number;
  readonly error?: boolean;
  readonly min: number;
  readonly tool: string;
}

export interface FixtureAgent {
  readonly compactions: readonly number[];
  readonly calls: readonly FixtureCall[];
  readonly endedMin: number | null;
  readonly id: string;
  readonly lastMin: number;
  readonly parent: string | null;
  readonly role: string;
  readonly runs: readonly Run[];
  readonly skills: readonly string[];
  readonly startedMin: number;
  readonly title: string;
}

export const FIXTURE_AGENTS: readonly FixtureAgent[] = [
  {
    calls: [
      { at: 95, min: 6, tool: "bash: gh pr checks 22688 --watch" },
      { at: 1210, min: 3, tool: "task: plan the queue move" },
    ],
    compactions: [640],
    endedMin: null,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    lastMin: 24,
    parent: null,
    role: "architect",
    runs: [
      [1420, 1180],
      [980, 900],
      [700, 610],
      [300, 250],
      [110, 24],
    ],
    skills: ["landing-a-pr", "legion-plan-review", "using-dispatch"],
    startedMin: 3 * 24 * 60,
    title: "Lead INFRA-9412: grading jobs on Kueue",
  },
  {
    calls: [
      { at: 540, min: 41, tool: "bash: bazel test //packages/grader/..." },
      { at: 420, min: 18, tool: "bash: docker build -t grader:kueue ." },
      { at: 300, error: true, min: 12, tool: "bash: kubectl apply -k deploy/kueue" },
      { at: 190, min: 7, tool: "bash: bun run test:web" },
    ],
    compactions: [760, 455],
    endedMin: null,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f02",
    lastMin: 128,
    parent: null,
    role: "implementer",
    runs: [
      [1150, 700],
      [640, 128],
    ],
    skills: ["running-heavy-jobs", "developing-ci"],
    startedMin: 1160,
    title: "Move grading Jobs to the cluster queue",
  },
  {
    calls: [{ at: 470, min: 22, tool: "bash: bun run e2e -- grading" }],
    compactions: [],
    endedMin: 385,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f03",
    lastMin: 385,
    parent: null,
    role: "tester",
    runs: [[520, 385]],
    skills: ["verification-before-completion"],
    startedMin: 525,
    title: "Run the grading suite on the new queue",
  },
  {
    calls: [{ at: 40, min: 9, tool: "bash: gh pr diff 22688" }],
    compactions: [],
    endedMin: null,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f04",
    lastMin: 1,
    parent: null,
    role: "reviewer",
    runs: [[85, 0]],
    skills: ["ce-code-review"],
    startedMin: 88,
    title: "Review #22688 Kueue queue for grading",
  },
  {
    calls: [{ at: 1290, min: 4, tool: "read: packages/grader/queue.go" }],
    compactions: [],
    endedMin: 1240,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f05",
    lastMin: 1240,
    parent: null,
    role: "planner",
    runs: [[1380, 1240]],
    skills: ["writing-plans"],
    startedMin: 1385,
    title: "Plan the grading queue move",
  },
];

export const FIXTURE_SUBAGENTS: readonly FixtureAgent[] = [
  {
    calls: [{ at: 470, min: 14, tool: "bash: go test ./packages/grader/queue/..." }],
    compactions: [],
    endedMin: 330,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f12",
    lastMin: 330,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f02",
    role: "implementer",
    runs: [[640, 330]],
    skills: [],
    startedMin: 640,
    title: "Fix the ClusterQueue name in the manifests",
  },
  {
    calls: [{ at: 560, min: 9, tool: "bash: bun run e2e -- queue" }],
    compactions: [],
    endedMin: 480,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f13",
    lastMin: 480,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f02",
    role: "tester",
    runs: [[620, 480]],
    skills: [],
    startedMin: 620,
    title: "Write the browser test for the queue page",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 700,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f14",
    lastMin: 700,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f02",
    role: "explorer",
    runs: [[980, 700]],
    skills: [],
    startedMin: 980,
    title: "Find every caller of the old queue",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 1200,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f21",
    lastMin: 1200,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    role: "plan-reviewer",
    runs: [[1400, 1200]],
    skills: [],
    startedMin: 1400,
    title: "Check the plan against the goal",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 905,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f22",
    lastMin: 905,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    role: "explorer",
    runs: [[975, 905]],
    skills: [],
    startedMin: 975,
    title: "Read how grading Jobs are queued today",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 900,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f23",
    lastMin: 900,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    role: "explorer",
    runs: [[960, 900]],
    skills: [],
    startedMin: 960,
    title: "List the teams that grade each day",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 252,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f24",
    lastMin: 252,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    role: "goal-checker",
    runs: [[300, 252]],
    skills: [],
    startedMin: 300,
    title: "Check the goal after the first merge",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 400,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f31",
    lastMin: 400,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f03",
    role: "tester",
    runs: [[515, 400]],
    skills: [],
    startedMin: 515,
    title: "Run the suite on eight nodes",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 390,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f32",
    lastMin: 390,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f03",
    role: "tester",
    runs: [[510, 390]],
    skills: [],
    startedMin: 510,
    title: "Run the suite on two nodes",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 46,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f41",
    lastMin: 46,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f04",
    role: "security-reviewer",
    runs: [[84, 46]],
    skills: [],
    startedMin: 84,
    title: "Check the queue quota for abuse",
  },
  {
    calls: [],
    compactions: [],
    endedMin: null,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f42",
    lastMin: 1,
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f04",
    role: "bug-finder",
    runs: [[82, 0]],
    skills: [],
    startedMin: 82,
    title: "Look for lost jobs during the switch",
  },
];

function at(now: number, minAgo: number): string {
  return new Date(now - minAgo * MINUTE).toISOString();
}

function bucketsOf(
  agent: FixtureAgent,
  window: ActivityWindow,
  bucketMs: number,
  now: number
): TimelineBucket[] {
  const start = Date.parse(window.from);
  const end = Math.min(Date.parse(window.to), now);
  const count = Math.ceil((end - start) / bucketMs);
  const rows: TimelineBucket[] = [];
  for (let bucket = 0; bucket < count; bucket += 1) {
    const from = start + bucket * bucketMs;
    const to = from + bucketMs;
    const overlaps = ([fromAgo, toAgo]: Run) =>
      now - fromAgo * MINUTE < to && now - toAgo * MINUTE > from;
    const run = agent.runs.find(overlaps);
    const subagents = FIXTURE_SUBAGENTS.filter(
      (child) => child.parent === agent.id && child.runs.some(overlaps)
    ).length;
    const compactions = agent.compactions.filter((ago) => {
      const when = now - ago * MINUTE;
      return when >= from && when < to;
    }).length;
    if (run === undefined && compactions === 0) continue;
    rows.push({
      bucket,
      compactions,
      sessions: run === undefined ? 0 : 1,
      subagents: run === undefined ? 0 : subagents,
    });
  }
  return rows;
}

function activeMs(agent: FixtureAgent, window: ActivityWindow, now: number): number {
  const start = Date.parse(window.from);
  const end = Math.min(Date.parse(window.to), now);
  return agent.runs.reduce((sum, [fromAgo, toAgo]) => {
    const from = Math.max(start, now - fromAgo * MINUTE);
    const to = Math.min(end, now - toAgo * MINUTE);
    return sum + Math.max(0, to - from);
  }, 0);
}

function timeOf(agent: FixtureAgent, window: ActivityWindow, now: number): TimeByState {
  const ms = activeMs(agent, window, now);
  const tools = agent.calls.reduce((sum, call) => sum + call.min * MINUTE, 0);
  const toolWork = Math.min(ms * 0.45, tools * 2.5);
  const toolWait = ms * 0.12;
  return { model: ms - toolWork - toolWait, tool_wait: toolWait, tool_work: toolWork };
}

const SUBAGENTS_UNKNOWN = {
  detail: "traces do not name a parent yet",
  reason: "parent_unknown",
} as const;

const NOW_UNKNOWN = {
  detail: "traces give steps, not the current state",
  reason: "now_unknown",
} as const;

const FIXTURE_TELEMETRY = { note: null, state: "configured" } as const;

function windowOf(window: ActivityWindow, bucketMs: number) {
  return {
    bucket_ms: bucketMs,
    buckets: Math.ceil((Date.parse(window.to) - Date.parse(window.from)) / bucketMs),
    window,
  };
}

export function fixtureBucketMs(window: ActivityWindow): number {
  const span = Date.parse(window.to) - Date.parse(window.from);
  return Math.max(5 * MINUTE, Math.ceil(span / 96 / MINUTE) * MINUTE);
}

function roleSession(
  agent: FixtureAgent,
  window: ActivityWindow,
  bucketMs: number,
  now: number
): RoleSession {
  return {
    active_ms: activeMs(agent, window, now),
    active_ms_unknown: null,
    activity: bucketsOf(agent, window, bucketMs, now),
    activity_unknown: null,
    cut_coverage: null,
    ended_at: agent.endedMin === null ? window.to : at(now, agent.endedMin),
    host_ref: "h1",
    last_event_at: at(now, agent.lastMin),
    last_event_at_unknown: null,
    now: null,
    now_unknown: NOW_UNKNOWN,
    role: agent.role,
    session_id: agent.id,
    started_at: at(now, agent.startedMin),
    time_by_state: timeOf(agent, window, now),
    time_by_state_unknown: null,
    title: agent.title,
  };
}

function inWindow(agent: FixtureAgent, window: ActivityWindow, now: number): boolean {
  const started = now - agent.startedMin * MINUTE;
  const ended = agent.endedMin === null ? now : now - agent.endedMin * MINUTE;
  return started < Date.parse(window.to) && ended > Date.parse(window.from);
}

export function fixtureIssueSessions(
  window: ActivityWindow,
  now: number,
  role?: string
): IssueSessions {
  const bucketMs = fixtureBucketMs(window);
  const items = FIXTURE_AGENTS.filter(
    (agent) => inWindow(agent, window, now) && (role === undefined || agent.role === role)
  ).map((agent) => roleSession(agent, window, bucketMs, now));
  return {
    ...windowOf(window, bucketMs),
    coverage: [],
    items,
    limit: 200,
    observed_at: new Date(now).toISOString(),
    offset: 0,
    telemetry: FIXTURE_TELEMETRY,
    total: items.length,
    total_unknown: null,
  };
}

function toolCalls(agent: FixtureAgent, now: number): SessionToolCall[] {
  return [...agent.calls]
    .sort((a, b) => b.min - a.min)
    .map((call, index) => ({
      call_id: `${agent.id}-call-${index}`,
      class: "unknown",
      duration_ms: call.min * MINUTE,
      ended_at: at(now, call.at - call.min),
      exit_code: call.error === true ? 1 : 0,
      host_ref: "h1",
      is_async: false,
      is_error: call.error === true,
      session_id: agent.id,
      skill_loads: [],
      started_at: at(now, call.at),
      tool: call.tool,
    }));
}

function sessionMarks(agent: FixtureAgent, window: ActivityWindow, now: number): TimelineMark[] {
  const bucketMs = fixtureBucketMs(window);
  const start = Date.parse(window.from);
  const mark = (
    minAgo: number,
    kind: string,
    label: string,
    author: string | null = agent.role,
    authorKind: TimelineMark["author_kind"] = "agent"
  ): TimelineMark => ({
    at: at(now, minAgo),
    author,
    author_kind: author === null ? null : authorKind,
    bucket: Math.floor((now - minAgo * MINUTE - start) / bucketMs),
    href: null,
    id: `${agent.id}-${kind}-${minAgo}`,
    kind,
    label,
    truncated: false,
  });
  const marks = [
    mark(agent.startedMin, "visits", `started on ${FIXTURE_ISSUE}`),
    ...agent.compactions.map((minAgo) => mark(minAgo, "compaction", "compacted its context")),
    ...agent.calls
      .filter((call) => call.error === true)
      .map((call) =>
        mark(call.at - call.min, "comment.created", `reported that ${call.tool} failed`)
      ),
    mark(agent.lastMin, "comment.created", "posted a progress note"),
  ];
  if (agent.role === "implementer") {
    marks.push(
      mark(700, "pull.opened", `opened #${FIXTURE_PULL.number}`),
      mark(150, "issue.updated", "moved it to Needs review"),
      mark(610, "comment.created", "asked to keep the old queue for a day", "alice", "person")
    );
  }
  if (agent.role === "reviewer") {
    marks.push(mark(60, "ask.opened", "asked whether the quota is per team"));
  }
  return marks
    .filter((one) => Date.parse(one.at) >= start && Date.parse(one.at) <= now)
    .sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
}

function subagentsOf(agent: FixtureAgent, window: ActivityWindow, now: number): SessionAgent[] {
  const bucketMs = fixtureBucketMs(window);
  return FIXTURE_SUBAGENTS.filter((other) => other.parent === agent.id).map((child) => ({
    activity: bucketsOf(child, window, bucketMs, now),
    activity_unknown: null,
    compactions: child.compactions.length,
    compactions_unknown: null,
    ended_at: child.endedMin === null ? null : at(now, child.endedMin),
    host_ref: "h1",
    last_event_at: at(now, child.lastMin),
    now: null,
    now_unknown: NOW_UNKNOWN,
    role: child.role,
    session_id: child.id,
    started_at: at(now, child.startedMin),
    title: child.title,
  }));
}

export function fixtureSessionDetail(
  id: string,
  window: ActivityWindow,
  now: number
): SessionDetail | undefined {
  const agent = [...FIXTURE_AGENTS, ...FIXTURE_SUBAGENTS].find((one) => one.id === id);
  if (agent === undefined) return undefined;
  const bucketMs = fixtureBucketMs(window);
  const start = Date.parse(window.from);
  const compactions = agent.compactions
    .filter((minAgo) => now - minAgo * MINUTE >= start)
    .map((minAgo) => ({ at: at(now, minAgo), id: `${agent.id}-compaction-${minAgo}` }));
  const subagents = subagentsOf(agent, window, now);
  return {
    ...windowOf(window, bucketMs),
    active_ms: activeMs(agent, window, now),
    active_ms_unknown: null,
    activity: bucketsOf(agent, window, bucketMs, now),
    activity_unknown: null,
    compactions,
    compactions_unknown: null,
    coverage: [],
    cut_coverage: null,
    ended_at: agent.endedMin === null ? null : at(now, agent.endedMin),
    events: sessionMarks(agent, window, now),
    events_unknown: null,
    host_ref: "h1",
    issues: [FIXTURE_ISSUE],
    last_event_at: at(now, agent.lastMin),
    last_event_at_unknown: null,
    longest_tool_calls: toolCalls(agent, now),
    longest_tool_calls_unknown: null,
    now: null,
    now_unknown: NOW_UNKNOWN,
    observed_at: new Date(now).toISOString(),
    parent_session: agent.parent,
    reach: "link",
    role: agent.role,
    session_id: agent.id,
    skills: agent.skills.map((name, index) => ({
      at: at(now, agent.startedMin - index * 5),
      host_ref: "h1",
      method: "read",
      name,
      partial: false,
      session_id: agent.id,
    })),
    skills_unknown: null,
    started_at: at(now, agent.startedMin),
    subagents,
    subagents_unknown: subagents.length === 0 ? SUBAGENTS_UNKNOWN : null,
    telemetry: FIXTURE_TELEMETRY,
    time_by_state: timeOf(agent, window, now),
    time_by_state_unknown: null,
    title: agent.title,
    window,
    worker_role: agent.role,
  };
}

function reviewLine(now: number): StuckLine {
  const reviewer = FIXTURE_AGENTS[3];
  return {
    last_moved_at: at(now, 150),
    last_moved_by: "implementer",
    last_moved_reason: "moved to Needs review",
    next_actor: {
      basis: "claim",
      kind: "session",
      label: "Reviewer",
      login: null,
      reason: null,
      session: reviewer?.id ?? null,
      url: null,
    },
    waits_on: {
      ask: null,
      issue: null,
      kind: "review",
      label: `review of #${FIXTURE_PULL.number}`,
      reason: null,
      session: reviewer?.id ?? null,
      since: at(now, 150),
      since_basis: "status",
      since_unknown: null,
      url: `https://github.com/${FIXTURE_PULL.repo}/pull/${FIXTURE_PULL.number}`,
    },
  };
}

export function fixtureStuckPage(window: ActivityWindow, now: number): PageOfIssueRow {
  const line = reviewLine(now);
  return {
    items: [
      {
        key: FIXTURE_ISSUE,
        parent: "INFRA-9300",
        state: "needs_review",
        stuck: {
          line,
          pulls: [
            {
              issues: [FIXTURE_ISSUE],
              line,
              number: FIXTURE_PULL.number,
              repo: FIXTURE_PULL.repo,
              title: "Queue grading Jobs on the Kueue cluster queue",
              url: `https://github.com/${FIXTURE_PULL.repo}/pull/${FIXTURE_PULL.number}`,
            },
          ],
        },
        title: FIXTURE_TITLE,
      },
    ],
    limit: 200,
    offset: 0,
    stuck: {
      as_of: new Date(now).toISOString(),
      inactivity_ms: 30 * MINUTE,
      lines: 1,
      movement: { issues: "events", pulls: "github" },
      notes: [],
    },
    telemetry: FIXTURE_TELEMETRY,
    total: 1,
    total_unknown: null,
    window,
  };
}

export function fixturePulls(): PageOfIssuePullRequestV2 {
  return {
    items: [
      { number: FIXTURE_PULL.number, repo: FIXTURE_PULL.repo, state: "open" },
      { number: 22597, repo: FIXTURE_PULL.repo, state: "merged" },
      { number: 22561, repo: FIXTURE_PULL.repo, state: "closed" },
    ],
    limit: 200,
    offset: 0,
    revision: "r1",
    total: 3,
  };
}
