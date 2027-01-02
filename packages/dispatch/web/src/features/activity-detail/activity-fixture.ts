import type {
  IssueAgent,
  IssueSessions,
  PageOfIssuePullRequestV2,
  PageOfIssueRow,
  SessionDetail,
  SessionStep,
  SessionSubagent,
  SessionToolCall,
  SpanBucket,
  SpanTime,
  StuckLine,
  SubagentBucket,
  SubagentSum,
  TimelineMark,
  ToolTime,
  Window,
} from "@legion/contracts/dispatch-api-v2";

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
  readonly wait?: string;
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
  readonly startedMin: number;
  readonly title: string;
}

export const FIXTURE_AGENTS: readonly FixtureAgent[] = [
  {
    calls: [
      { at: 95, min: 6, tool: "bash", wait: "poll" },
      { at: 1210, min: 3, tool: "task" },
    ],
    compactions: [640],
    endedMin: null,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    parent: null,
    lastMin: 24,
    role: "architect",
    runs: [
      [1420, 1180],
      [980, 900],
      [700, 610],
      [300, 250],
      [110, 24],
    ],
    startedMin: 3 * 24 * 60,
    title: "Lead INFRA-9412: grading jobs on Kueue",
  },
  {
    calls: [
      { at: 540, min: 41, tool: "bash" },
      { at: 420, min: 18, tool: "bash" },
      { at: 300, error: true, min: 12, tool: "bash" },
      { at: 190, min: 7, tool: "bash" },
    ],
    compactions: [760, 455],
    endedMin: null,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f02",
    parent: null,
    lastMin: 128,
    role: "implementer",
    runs: [
      [1150, 700],
      [640, 128],
    ],
    startedMin: 1160,
    title: "Move grading Jobs to the cluster queue",
  },
  {
    calls: [{ at: 470, min: 22, tool: "bash" }],
    compactions: [],
    endedMin: 385,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f03",
    parent: null,
    lastMin: 385,
    role: "tester",
    runs: [[520, 385]],
    startedMin: 525,
    title: "Run the grading suite on the new queue",
  },
  {
    calls: [{ at: 40, min: 9, tool: "bash" }],
    compactions: [],
    endedMin: null,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f04",
    parent: null,
    lastMin: 1,
    role: "reviewer",
    runs: [[85, 0]],
    startedMin: 88,
    title: "Review #22688 Kueue queue for grading",
  },
  {
    calls: [{ at: 1290, min: 4, tool: "read" }],
    compactions: [],
    endedMin: 1240,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f05",
    parent: null,
    lastMin: 1240,
    role: "planner",
    runs: [[1380, 1240]],
    startedMin: 1385,
    title: "Plan the grading queue move",
  },
];

export const FIXTURE_SUBAGENTS: readonly FixtureAgent[] = [
  {
    calls: [{ at: 470, min: 14, tool: "bash" }],
    compactions: [],
    endedMin: 330,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f12",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f02",
    lastMin: 330,
    role: "task",
    runs: [[640, 330]],
    startedMin: 640,
    title: "Fix the ClusterQueue name in the manifests",
  },
  {
    calls: [{ at: 560, min: 9, tool: "bash" }],
    compactions: [],
    endedMin: 480,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f13",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f02",
    lastMin: 480,
    role: "tester",
    runs: [[620, 480]],
    startedMin: 620,
    title: "Write the browser test for the queue page",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 700,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f14",
    parent: null,
    lastMin: 700,
    role: "explorer",
    runs: [[980, 700]],
    startedMin: 980,
    title: "Find every caller of the old queue",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 1200,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f21",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    lastMin: 1200,
    role: "plan-reviewer",
    runs: [[1400, 1200]],
    startedMin: 1400,
    title: "Check the plan against the goal",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 905,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f22",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    lastMin: 905,
    role: "explorer",
    runs: [[975, 905]],
    startedMin: 975,
    title: "Read how grading Jobs are queued today",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 900,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f23",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    lastMin: 900,
    role: "explorer",
    runs: [[960, 900]],
    startedMin: 960,
    title: "List the teams that grade each day",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 252,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f24",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f01",
    lastMin: 252,
    role: "goal-checker",
    runs: [[300, 252]],
    startedMin: 300,
    title: "Check the goal after the first merge",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 400,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f31",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f03",
    lastMin: 400,
    role: "tester",
    runs: [[515, 400]],
    startedMin: 515,
    title: "Run the suite on eight nodes",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 390,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f32",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f03",
    lastMin: 390,
    role: "tester",
    runs: [[510, 390]],
    startedMin: 510,
    title: "Run the suite on two nodes",
  },
  {
    calls: [],
    compactions: [],
    endedMin: 46,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f41",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f04",
    lastMin: 46,
    role: "security-reviewer",
    runs: [[84, 46]],
    startedMin: 84,
    title: "Check the queue quota for abuse",
  },
  {
    calls: [],
    compactions: [],
    endedMin: null,
    id: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f42",
    parent: "01a2f3c4-7b1e-7d2a-9c4f-3e5a8b0d1f04",
    lastMin: 1,
    role: "bug-finder",
    runs: [[82, 0]],
    startedMin: 82,
    title: "Look for lost jobs during the switch",
  },
];

function at(now: number, minAgo: number): string {
  return new Date(now - minAgo * MINUTE).toISOString();
}

function clipped(run: Run, from: number, to: number, now: number): number {
  const [fromAgo, toAgo] = run;
  return Math.max(0, Math.min(to, now - toAgo * MINUTE) - Math.max(from, now - fromAgo * MINUTE));
}

function windowEnd(window: Window, now: number): number {
  return Math.min(Date.parse(window.to), now);
}

function bucketsOf(
  agent: FixtureAgent,
  window: Window,
  bucketMs: number,
  now: number
): SpanBucket[] {
  const start = Date.parse(window.from);
  const count = Math.ceil((windowEnd(window, now) - start) / bucketMs);
  const rows: SpanBucket[] = [];
  for (let bucket = 0; bucket < count; bucket += 1) {
    const from = start + bucket * bucketMs;
    const to = Math.min(from + bucketMs, windowEnd(window, now));
    const inside = agent.runs.reduce((sum, run) => sum + clipped(run, from, to, now), 0);
    const compactions = agent.compactions.filter((ago) => {
      const when = now - ago * MINUTE;
      return when >= from && when < to;
    }).length;
    if (inside === 0 && compactions === 0) continue;
    const busy = inside * (0.35 + 0.15 * ((bucket * 7 + agent.id.length) % 5));
    const toolMs = Math.round(busy * 0.4);
    const modelMs = Math.round(busy - toolMs);
    const waitingMs = Math.round(toolMs * 0.2);
    rows.push({
      active_ms: modelMs + toolMs,
      at: new Date(from).toISOString(),
      bucket,
      compactions,
      model_ms: modelMs,
      tool_ms: toolMs,
      waiting_ms: waitingMs,
      work_ms: modelMs + toolMs - waitingMs,
    });
  }
  return rows;
}

function byTool(agent: FixtureAgent): Record<string, ToolTime> {
  const tools: Record<string, ToolTime> = {};
  for (const call of agent.calls) {
    const held = tools[call.tool] ?? { calls: 0, ms: 0 };
    tools[call.tool] = { calls: held.calls + 1, ms: held.ms + call.min * MINUTE };
  }
  return tools;
}

function timeOf(
  agent: FixtureAgent,
  buckets: readonly SpanBucket[],
  window: Window,
  now: number
): SpanTime {
  const start = Date.parse(window.from);
  const end = windowEnd(window, now);
  const active = agent.runs.filter((run) => clipped(run, start, end, now) > 0);
  const firstRun = Math.min(...active.map(([fromAgo]) => now - fromAgo * MINUTE));
  const lastRun = Math.max(...active.map(([, toAgo]) => now - toAgo * MINUTE));
  const sum = (pick: (bucket: SpanBucket) => number) =>
    buckets.reduce((total, bucket) => total + pick(bucket), 0);
  const modelMs = sum((bucket) => bucket.model_ms);
  const toolMs = sum((bucket) => bucket.tool_ms);
  return {
    active_ms: modelMs + toolMs,
    by_tool: byTool(agent),
    model_ms: modelMs,
    span_ms: active.length === 0 ? 0 : Math.min(end, lastRun) - Math.max(start, firstRun),
    tool_ms: toolMs,
    waiting_ms: sum((bucket) => bucket.waiting_ms),
    work_ms: sum((bucket) => bucket.work_ms),
  };
}

function windowOf(window: Window, bucketMs: number) {
  return {
    bucket_ms: bucketMs,
    buckets: Math.ceil((Date.parse(window.to) - Date.parse(window.from)) / bucketMs),
    window,
  };
}

export function fixtureBucketMs(window: Window): number {
  const span = Date.parse(window.to) - Date.parse(window.from);
  return span <= 8 * 60 * MINUTE ? 5 * MINUTE : 60 * MINUTE;
}

const NO_HOLD = {
  detail: "a subagent works under its agent's claim",
  reason: "no_hold_recorded",
} as const;

const COST_IN_AGENT = {
  detail: "the gateway records a subagent's calls under its agent",
  reason: "cost_in_agent",
} as const;

function lastStep(agent: FixtureAgent, now: number): SessionStep {
  return {
    at: at(now, agent.lastMin),
    error_type: "",
    is_error: false,
    kind: "model",
    name: "claude-opus-5-5",
  };
}

function figures(
  agent: FixtureAgent,
  subagent: boolean,
  window: Window,
  now: number
): Omit<IssueAgent, "longest_tool_calls" | "subagents"> {
  const start = Date.parse(window.from);
  const buckets = bucketsOf(agent, window, fixtureBucketMs(window), now);
  const spanned = buckets.length > 0;
  return {
    activity: buckets,
    alive: subagent ? null : agent.endedMin === null,
    alive_unknown: subagent ? NO_HOLD : null,
    claimed_at: subagent ? null : at(now, Math.min(agent.startedMin, (now - start) / MINUTE)),
    compactions: agent.compactions
      .filter((minAgo) => now - minAgo * MINUTE >= start)
      .map((minAgo) => ({ at: at(now, minAgo), id: `${agent.id}-compaction-${minAgo}` })),
    cost:
      subagent || !spanned
        ? null
        : {
            calls: 180 + agent.runs.length * 40,
            unpriced_calls: 0,
            usd_recorded: 12.4 * agent.runs.length,
          },
    cost_unknown: subagent
      ? COST_IN_AGENT
      : spanned
        ? null
        : { detail: "no spans in the window", reason: "no_spans" },
    ended:
      subagent || agent.endedMin === null ? null : { at: at(now, agent.endedMin), how: "released" },
    errors: spanned ? agent.calls.filter((call) => call.error === true).length : null,
    last_event_at: spanned ? at(now, agent.lastMin) : null,
    last_step: spanned ? lastStep(agent, now) : null,
    role: subagent ? null : agent.role,
    session_id: agent.id,
    started_at: spanned ? at(now, Math.min(agent.startedMin, (now - start) / MINUTE)) : null,
    time_by_part: spanned ? timeOf(agent, buckets, window, now) : null,
    title: agent.title,
  };
}

function inWindow(agent: FixtureAgent, window: Window, now: number): boolean {
  const started = now - agent.startedMin * MINUTE;
  const ended = agent.endedMin === null ? now : now - agent.endedMin * MINUTE;
  return started < Date.parse(window.to) && ended > Date.parse(window.from);
}

function addTime(into: { -readonly [K in keyof SpanTime]: SpanTime[K] }, time: SpanTime): void {
  into.active_ms += time.active_ms;
  into.model_ms += time.model_ms;
  into.span_ms += time.span_ms;
  into.tool_ms += time.tool_ms;
  into.waiting_ms += time.waiting_ms;
  into.work_ms += time.work_ms;
}

function subagentSum(window: Window, now: number, parent: string | null): SubagentSum {
  const bucketMs = fixtureBucketMs(window);
  const shown = FIXTURE_SUBAGENTS.filter(
    (agent) => agent.parent === parent && inWindow(agent, window, now)
  );
  const byBucket = new Map<number, SubagentBucket>();
  const time = {
    active_ms: 0,
    by_tool: {},
    model_ms: 0,
    span_ms: 0,
    tool_ms: 0,
    waiting_ms: 0,
    work_ms: 0,
  };
  const byName: Record<string, number> = {};
  let compactions = 0;
  let lastStepAt: number | null = null;
  for (const agent of shown) {
    byName[agent.role] = (byName[agent.role] ?? 0) + 1;
    const step = now - agent.lastMin * MINUTE;
    if (step <= windowEnd(window, now)) lastStepAt = Math.max(lastStepAt ?? step, step);
    const buckets = bucketsOf(agent, window, bucketMs, now);
    addTime(time, timeOf(agent, buckets, window, now));
    for (const bucket of buckets) {
      compactions += bucket.compactions;
      const held = byBucket.get(bucket.bucket);
      byBucket.set(bucket.bucket, {
        active: (held?.active ?? 0) + (bucket.model_ms + bucket.tool_ms > 0 ? 1 : 0),
        at: bucket.at,
        bucket: bucket.bucket,
        compactions: (held?.compactions ?? 0) + bucket.compactions,
      });
    }
  }
  return {
    activity: [...byBucket.values()].sort((a, b) => a.bucket - b.bucket),
    by_name: byName,
    compactions,
    count: shown.length,
    last_step_at: lastStepAt === null ? null : new Date(lastStepAt).toISOString(),
    time_by_part: time,
  };
}

export function fixtureIssueSessions(window: Window, now: number, role?: string): IssueSessions {
  const bucketMs = fixtureBucketMs(window);
  const items = FIXTURE_AGENTS.filter(
    (agent) => inWindow(agent, window, now) && (role === undefined || agent.role === role)
  ).map((agent) => ({
    ...figures(agent, false, window, now),
    longest_tool_calls: toolCalls(agent, now),
    subagents: subagentSum(window, now, agent.id),
  }));
  return {
    ...windowOf(window, bucketMs),
    issue: { key: FIXTURE_ISSUE, title: FIXTURE_TITLE },
    items,
    observed_at: new Date(now).toISOString(),
    spans_unknown: null,
    subagents_parent_unknown: subagentSum(window, now, null),
  };
}

function toolCalls(agent: FixtureAgent, now: number): SessionToolCall[] {
  return [...agent.calls]
    .sort((a, b) => b.min - a.min)
    .map((call, index) => ({
      call_id: `${agent.id}-call-${index}`,
      duration_ms: call.min * MINUTE,
      ended_at: at(now, call.at - call.min),
      error_type: call.error === true ? "exit_status" : "",
      is_error: call.error === true,
      started_at: at(now, call.at),
      tool: call.tool,
      wait_kind: call.wait ?? "",
    }));
}

function sessionMarks(agent: FixtureAgent, window: Window, now: number): TimelineMark[] {
  const bucketMs = fixtureBucketMs(window);
  const start = Date.parse(window.from);
  const mark = (
    minAgo: number,
    kind: string,
    label: string,
    href: string | null = null
  ): TimelineMark => ({
    at: at(now, minAgo),
    author: agent.role,
    author_kind: "agent",
    bucket: Math.floor((now - minAgo * MINUTE - start) / bucketMs),
    href,
    id: `${agent.id}-${kind}-${minAgo}`,
    kind,
    label,
    truncated: false,
  });
  const marks = [
    mark(agent.startedMin, "issue.claimed", "claimed the issue", `dispatch://${FIXTURE_ISSUE}`),
    ...agent.calls
      .filter((call) => call.error === true)
      .map((call) =>
        mark(
          call.at - call.min,
          "comment.created",
          "kubectl apply failed: the ClusterQueue name was wrong. Fixed in 4f2c1a9."
        )
      ),
    mark(
      agent.lastMin,
      "comment.created",
      `${agent.title}: this step is done, the next one is in the plan.`
    ),
  ];
  if (agent.role === "implementer") {
    marks.push(mark(150, "issue.updated", "moved to needs review"));
  }
  if (agent.role === "reviewer") {
    marks.push(mark(60, "ask.opened", "Is the grading quota per team or per project?"));
  }
  return marks
    .filter((one) => Date.parse(one.at) >= start && Date.parse(one.at) <= now)
    .sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
}

export function fixtureSessionDetail(
  id: string,
  window: Window,
  now: number
): SessionDetail | undefined {
  const main = FIXTURE_AGENTS.find((one) => one.id === id);
  const agent = main ?? FIXTURE_SUBAGENTS.find((one) => one.id === id);
  if (agent === undefined) return undefined;
  return {
    ...windowOf(window, fixtureBucketMs(window)),
    ...figures(agent, main === undefined, window, now),
    agent_name: main === undefined ? agent.role : "",
    events: main === undefined ? [] : sessionMarks(agent, window, now),
    issues: [{ key: FIXTURE_ISSUE, title: FIXTURE_TITLE }],
    longest_tool_calls: toolCalls(agent, now),
    observed_at: new Date(now).toISOString(),
    parent_session_id: agent.parent,
    spans_unknown: null,
    subagents: FIXTURE_SUBAGENTS.filter(
      (child) => child.parent === agent.id && inWindow(child, window, now)
    ).map((child): SessionSubagent => {
      const shown = figures(child, true, window, now);
      return {
        active_buckets: shown.activity
          .filter((bucket) => bucket.active_ms > 0 || bucket.compactions > 0)
          .map((bucket) => bucket.bucket),
        activity: shown.activity,
        agent_name: child.role,
        compactions: shown.compactions,
        errors: shown.errors,
        last_event_at: shown.last_event_at,
        last_step: shown.last_step,
        parent_session_id: agent.id,
        session_id: child.id,
        started_at: shown.started_at,
        time_by_part: shown.time_by_part,
      };
    }),
  };
}

const FIXTURE_TELEMETRY = { note: null, state: "configured" } as const;

function issueLine(now: number): StuckLine {
  return {
    last_moved_at: at(now, 150),
    last_moved_by: "a Dispatch status change",
    last_moved_reason: null,
    next_actor: {
      basis: null,
      kind: "none",
      label: null,
      login: null,
      reason: "Dispatch records no requested reviewer of an issue in review.",
      session: null,
      url: null,
    },
    waits_on: {
      ask: null,
      issue: FIXTURE_ISSUE,
      kind: "review",
      label: "Needs review",
      reason: null,
      session: null,
      since: at(now, 150),
      since_basis: "When the issue entered review.",
      since_unknown: null,
      url: null,
    },
  };
}

function pullLine(now: number): StuckLine {
  const reviewer = FIXTURE_AGENTS[3];
  return {
    last_moved_at: at(now, 160),
    last_moved_by: "a new head commit",
    last_moved_reason: null,
    next_actor: {
      basis: "The session that holds the claim of the credited issue.",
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
      label: "No approval recorded",
      reason: null,
      session: null,
      since: at(now, 160),
      since_basis: "When the current head commit was pushed.",
      since_unknown: null,
      url: `https://github.com/${FIXTURE_PULL.repo}/pull/${FIXTURE_PULL.number}`,
    },
  };
}

export function fixtureStuckPage(window: Window, now: number): PageOfIssueRow {
  return {
    items: [
      {
        key: FIXTURE_ISSUE,
        parent: "INFRA-9300",
        state: "needs_review",
        stuck: {
          line: issueLine(now),
          pulls: [
            {
              issues: [FIXTURE_ISSUE],
              line: pullLine(now),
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
      inactivity_ms: 2 * 60 * MINUTE,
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
      {
        draft: false,
        failed_checks: [],
        number: FIXTURE_PULL.number,
        repo: FIXTURE_PULL.repo,
        state: "open",
      },
      { draft: false, failed_checks: [], number: 22597, repo: FIXTURE_PULL.repo, state: "merged" },
      { draft: null, failed_checks: [], number: 22561, repo: FIXTURE_PULL.repo, state: "closed" },
    ],
    limit: 200,
    offset: 0,
    revision: "r1",
    total: 3,
  };
}
