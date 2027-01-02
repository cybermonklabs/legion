// Demo data for the Timeline page: a scope that looks like a week of real work, for pictures and
// for reading the page by hand. `root=DEMO-1` answers a tree of eleven open issues and seventeen
// finished ones; `root=DEMO-2` answers a tree with one open issue. The fixture's other roots,
// and every answer it gives them, are untouched.
const generation = "demo-generation-2026-12-31.4";
const maxBuckets = 168;
const minuteMs = 60_000;
const hourMs = 3_600_000;

export const demoRoots: readonly string[] = ["DEMO-1", "DEMO-2"];

interface Span {
  from: number;
  to: number;
  peak: number;
  density?: number;
}

interface RowSpec {
  key: string;
  title: string;
  status: string;
  sessions: number;
  seed: number;
  spans: readonly Span[];
  marks?: readonly { at: number; kind: string }[];
}

const openRows: readonly RowSpec[] = [
  {
    key: "DEMO-1",
    title: "Show where agent time and money go",
    status: "in_progress",
    sessions: 46,
    seed: 11,
    spans: [
      { from: 0, to: 0.46, peak: 4, density: 0.82 },
      { from: 0.5, to: 1, peak: 5, density: 0.93 },
    ],
    marks: [
      { at: 0.17, kind: "session.compaction" },
      { at: 0.59, kind: "pull.opened" },
      { at: 0.92, kind: "session.compaction" },
    ],
  },
  {
    key: "DEMO-1377",
    title: "Stop the nightly boot matrix from timing out",
    status: "in_progress",
    sessions: 14,
    seed: 23,
    spans: [
      { from: 0, to: 0.34, peak: 4, density: 0.88 },
      { from: 0.68, to: 0.96, peak: 2, density: 0.8 },
    ],
    marks: [
      { at: 0.08, kind: "check.failed" },
      { at: 0.31, kind: "session.compaction" },
      { at: 0.86, kind: "session.compaction" },
    ],
  },
  {
    key: "DEMO-1420",
    title: "Keep the scope when a person moves between pages",
    status: "in_progress",
    sessions: 12,
    seed: 37,
    spans: [{ from: 0.54, to: 1, peak: 3, density: 0.9 }],
    marks: [
      { at: 0.71, kind: "session.compaction" },
      { at: 0.97, kind: "pull.opened" },
    ],
  },
  {
    key: "DEMO-1398",
    title: "Make the issue service scale to ten thousand rows",
    status: "needs_review",
    sessions: 9,
    seed: 53,
    spans: [
      { from: 0.09, to: 0.48, peak: 3, density: 0.86 },
      { from: 0.89, to: 1, peak: 1, density: 0.9 },
    ],
    marks: [{ at: 0.93, kind: "pull.merged" }],
  },
  {
    key: "DEMO-1409",
    title: "Cut the cold start of the grading image",
    status: "testing",
    sessions: 7,
    seed: 67,
    spans: [{ from: 0.28, to: 0.63, peak: 3, density: 0.84 }],
    marks: [
      { at: 0.35, kind: "session.compaction" },
      { at: 0.61, kind: "pull.merged" },
    ],
  },
  {
    key: "DEMO-1444",
    title: "Record a receipt for every number the page shows",
    status: "in_progress",
    sessions: 8,
    seed: 79,
    spans: [{ from: 0.44, to: 1, peak: 2, density: 0.74 }],
    marks: [{ at: 0.8, kind: "session.compaction" }],
  },
  {
    key: "DEMO-1362",
    title: "Give each pull request its own merge queue lane",
    status: "blocked",
    sessions: 5,
    seed: 91,
    spans: [{ from: 0, to: 0.21, peak: 2, density: 0.9 }],
    marks: [{ at: 0.19, kind: "changes-requested" }],
  },
  {
    key: "DEMO-1431",
    title: "Read the transcript store once for each session",
    status: "todo",
    sessions: 3,
    seed: 103,
    spans: [{ from: 0.79, to: 1, peak: 2, density: 0.82 }],
  },
  {
    key: "DEMO-1356",
    title: "Retire the legacy trial membership table",
    status: "backlog",
    sessions: 2,
    seed: 117,
    spans: [{ from: 0, to: 0.11, peak: 1, density: 0.95 }],
  },
  {
    key: "DEMO-1451",
    title: "Name every host in the coverage panel",
    status: "todo",
    sessions: 1,
    seed: 131,
    spans: [{ from: 0.95, to: 1, peak: 1, density: 1 }],
  },
  {
    key: "DEMO-1340",
    title: "Measure a replay's cost against what it proves",
    status: "needs_review",
    sessions: 0,
    seed: 149,
    spans: [],
  },
];

const finishedTitles: readonly string[] = [
  "Fold finished issues into one row",
  "Put now on the left of every lane",
  "Drop the second overview request on first paint",
  "Move the activity index onto the work disk",
  "Count a session's subagents in its own bar",
  "Keep the window picker after the back button",
  "State the import's cutoff once for the page",
  "Load the chart after the first paint",
  "Give an empty scope a named reason",
  "Stop the phone list from jumping when details open",
  "Name the classifier version in the receipt",
  "Read the roles of an issue in one request",
  "Prepare the density of the rolling windows",
  "Split work time from waiting time",
  "Mark a compaction on the lane that made it",
  "Keep the custom dates beside a long scope label",
  "Let an agent read the timeline through the API",
];

const singleRow: RowSpec = {
  key: "DEMO-2",
  title: "Keep the dashboard honest when a host falls behind",
  status: "in_progress",
  sessions: 6,
  seed: 211,
  spans: [{ from: 0.38, to: 1, peak: 3, density: 0.88 }],
  marks: [
    { at: 0.52, kind: "session.compaction" },
    { at: 0.94, kind: "pull.opened" },
  ],
};

const sessionTitles: Readonly<Record<string, readonly string[]>> = {
  architect: [
    "Plan the read model for the scope picker",
    "Split the page work into four changes",
    "Decide where the receipt is built",
    "Read the coverage rules with the reviewer",
    "Write the plan for the merge queue lane",
    "Check the design against the issue tree",
    "Size the change against the window",
    "Answer the reviewer on the receipt shape",
  ],
  implementer: [
    "Write the lane plot and its marks",
    "Add the finished issue fold",
    "Move the density into prepared windows",
    "Wire the inspector to the markers route",
    "Make the effort cell fit a phone",
    "Teach the ruler to start at now",
    "Carry the generation through each request",
    "Cache the subagent counts for a session",
  ],
  reviewer: [
    "Review the lane plot change",
    "Check the coverage panel wording",
    "Read the receipt for the totals",
    "Look for missed buckets in the density",
    "Review the phone layout at 390 px",
    "Check the events list against the store",
    "Read the API answer for one issue",
    "Review the finished issue page",
  ],
  tester: [
    "Run the browser checks at two widths",
    "Check the window picker after a back",
    "Test the empty scope answer",
    "Measure first paint with the chart",
    "Replay a fixed window against the store",
    "Check the marker filter counts",
    "Run the timeline suite on the new image",
    "Test the cursor of the second page",
  ],
};

const hosts: readonly string[] = [
  "legion-box-04",
  "legion-box-11",
  "legion-box-02",
  "agent-pod-7c4",
  "agent-pod-19a",
  "legion-box-08",
];

const transcriptLines: readonly { kind: string; text: string }[] = [
  {
    kind: "user",
    text: "Take the timeline page through the phone width and report what you find.",
  },
  {
    kind: "assistant",
    text: "I read the page at 390 px. The effort column cuts its third line, so I am measuring each line against its cell before I change the layout.",
  },
  {
    kind: "tool",
    text: "bun test web/src/surfaces/timeline — 48 pass, 0 fail (4.1 s)",
  },
  {
    kind: "assistant",
    text: "The cut came from the compact count format, not from the column width. The cell now shows 1.4K/2.9K and keeps the full value in its title.",
  },
  {
    kind: "tool",
    text: "agent-browser wait --text 'Measure browser activity' — found in 412 ms",
  },
  {
    kind: "assistant",
    text: "Both widths draw every row. I am opening a pull request with the fixture change and the two pictures.",
  },
];

function random(seed: number) {
  let state = seed >>> 0 || 1;
  return () => {
    state = (Math.imul(state, 1_664_525) + 1_013_904_223) >>> 0;
    return state / 4_294_967_296;
  };
}

function hash(text: string) {
  let value = 2_166_136_261;
  for (let i = 0; i < text.length; i++) {
    value = Math.imul(value ^ text.charCodeAt(i), 16_777_619) >>> 0;
  }
  return value >>> 0;
}

function laneBuckets(count: number, spec: RowSpec): number[] {
  const next = random(spec.seed);
  const lane = Array<number>(count).fill(0);
  for (const span of spec.spans) {
    const start = Math.max(0, Math.floor(span.from * count));
    const end = Math.min(count, Math.max(start + 1, Math.ceil(span.to * count)));
    const width = Math.max(1, end - start);
    for (let i = start; i < end; i++) {
      if (next() > (span.density ?? 0.85)) continue;
      const shape = Math.sin((Math.PI * (i - start + 0.5)) / width);
      const value = Math.round(span.peak * (0.4 + 0.6 * shape) * (0.75 + 0.5 * next()));
      lane[i] = Math.max(lane[i] ?? 0, Math.min(span.peak, Math.max(1, value)));
    }
  }
  return lane;
}

function maskedLane(lane: readonly number[], from: number, to: number, share: number): number[] {
  const count = lane.length;
  const start = Math.floor(from * count);
  const end = Math.ceil(to * count);
  return lane.map((value, index) =>
    index < start || index >= end
      ? 0
      : Math.min(value, Math.max(value > 0 ? 1 : 0, Math.round(value * share)))
  );
}

interface DemoTimeParts {
  work: number;
  waiting: number;
  stalled: number;
  interrupted: number;
  outsideClassifier: number;
  residualGap: number;
  unknown: number;
}

interface DemoMeasures {
  timeByState: Record<string, number> | null;
  timeByPart: DemoTimeParts;
  partialWorkSessions: number;
  activityThrough: string;
}

function measuresFor(lane: readonly number[], bucketMs: number, through: string): DemoMeasures {
  const busy = lane.reduce((total, value) => total + value * bucketMs, 0);
  const work = Math.round(busy * 0.78);
  const waiting = Math.round(busy * 0.12);
  const stalled = Math.round(busy * 0.06);
  const interrupted = Math.round(busy * 0.03);
  const unknown = busy - work - waiting - stalled - interrupted;
  return {
    timeByState:
      busy === 0
        ? null
        : {
            model: Math.round(work * 0.56),
            tool_work: work - Math.round(work * 0.56),
            message_wait: waiting,
            stalled,
            interrupted,
          },
    timeByPart: {
      work,
      waiting,
      stalled,
      interrupted,
      outsideClassifier: 0,
      residualGap: 0,
      unknown: Math.max(0, unknown),
    },
    partialWorkSessions: 0,
    activityThrough: through,
  };
}

function sumParts(rows: readonly { timeByPart: DemoTimeParts }[]): DemoTimeParts {
  return rows.reduce(
    (total, { timeByPart }) => ({
      work: total.work + timeByPart.work,
      waiting: total.waiting + timeByPart.waiting,
      stalled: total.stalled + timeByPart.stalled,
      interrupted: total.interrupted + timeByPart.interrupted,
      outsideClassifier: 0,
      residualGap: 0,
      unknown: total.unknown + timeByPart.unknown,
    }),
    {
      work: 0,
      waiting: 0,
      stalled: 0,
      interrupted: 0,
      outsideClassifier: 0,
      residualGap: 0,
      unknown: 0,
    }
  );
}

function markBuckets(spec: RowSpec, count: number) {
  const used = new Set<number>();
  const marks: { bucket: number; kind: string }[] = [];
  for (const { at, kind } of spec.marks ?? []) {
    const bucket = Math.min(count - 1, Math.max(0, Math.round(at * (count - 1))));
    if (used.has(bucket)) continue;
    used.add(bucket);
    marks.push({ bucket, kind });
  }
  return marks.sort((left, right) => left.bucket - right.bucket);
}

function issueRow(spec: RowSpec, count: number, bucketMs: number, through: string) {
  const lane = laneBuckets(count, spec);
  return {
    key: spec.key,
    title: spec.title,
    status: spec.status,
    sessions: spec.sessions,
    buckets: lane,
    ...measuresFor(lane, bucketMs, through),
    marks: markBuckets(spec, count),
  };
}

function finishedSpecs(): RowSpec[] {
  return finishedTitles.map((title, index) => ({
    key: `DEMO-1${200 + index * 7}`,
    title,
    status: "done",
    sessions: 1 + ((index * 3) % 6),
    seed: 307 + index * 13,
    spans: [
      {
        from: Math.max(0, 0.04 + ((index * 17) % 80) / 100),
        to: Math.min(1, 0.16 + ((index * 17) % 80) / 100),
        peak: 1 + (index % 3),
        density: 0.8,
      },
    ],
    marks: [{ at: Math.min(0.99, 0.15 + ((index * 17) % 80) / 100), kind: "pull.merged" }],
  }));
}

function specsFor(root: string): readonly RowSpec[] {
  return root === "DEMO-2" ? [singleRow] : openRows;
}

const roleShares: readonly {
  role: string;
  from: number;
  to: number;
  share: number;
  part: number;
}[] = [
  { role: "architect", from: 0, to: 0.38, share: 0.5, part: 0.16 },
  { role: "implementer", from: 0.1, to: 1, share: 0.85, part: 0.46 },
  { role: "reviewer", from: 0.5, to: 1, share: 0.45, part: 0.2 },
  { role: "tester", from: 0.32, to: 0.9, share: 0.4, part: 0.18 },
];

function rolesFor(spec: RowSpec, count: number, bucketMs: number, through: string) {
  const lane = laneBuckets(count, spec);
  let left = spec.sessions;
  const rows = roleShares.flatMap(({ role, from, to, share, part }, index) => {
    const masked = maskedLane(lane, from, to, share);
    const last = index === roleShares.length - 1;
    const sessions = Math.max(
      0,
      Math.min(left, last ? left : Math.round(spec.sessions * part) || (spec.sessions > 0 ? 1 : 0))
    );
    left -= sessions;
    if (sessions === 0 || masked.every((value) => value === 0)) return [];
    return [{ role, sessions, buckets: masked, ...measuresFor(masked, bucketMs, through) }];
  });
  return rows.sort((a, b) => b.timeByPart.work - a.timeByPart.work);
}

function sessionsFor(
  spec: RowSpec,
  role: string,
  count: number,
  bucketMs: number,
  window: { from: string; to: string },
  through: string
) {
  const definition = rolesFor(spec, count, bucketMs, through).find((row) => row.role === role);
  if (!definition) return [];
  const titles = sessionTitles[role] ?? sessionTitles.implementer ?? [];
  const start = Date.parse(window.from);
  const end = Date.parse(window.to);
  return Array.from({ length: Math.min(definition.sessions, 24) }, (_, index) => {
    const seed = hash(`${spec.key}:${role}:${index}`);
    const next = random(seed);
    const lane = definition.buckets.map((value) =>
      value === 0 ? 0 : next() < 0.55 ? Math.max(1, Math.round(value / 2)) : 0
    );
    const busy = lane.flatMap((value, bucket) => (value > 0 ? [bucket] : []));
    const first = busy[0] ?? Math.floor(count * 0.4);
    const final = busy[busy.length - 1] ?? Math.min(count - 1, first + 4);
    const compactions = busy
      .filter((_, position) => position > 0 && position % 7 === 0)
      .slice(0, 3);
    return {
      host: hosts[seed % hosts.length] ?? "legion-box-04",
      sessionId: `${(seed >>> 0).toString(16).padStart(8, "0")}-${role.slice(0, 3)}`,
      title: titles[index % titles.length] ?? "Work on the timeline page",
      startedAt: new Date(start + first * bucketMs).toISOString(),
      endedAt: new Date(Math.min(end, start + (final + 1) * bucketMs)).toISOString(),
      evidence: index % 3 === 0 ? ["title", "folder"] : index % 3 === 1 ? ["claim"] : ["parent"],
      buckets: lane,
      ...measuresFor(lane, bucketMs, through),
      compactions,
    };
  });
}

function allSessions(
  spec: RowSpec,
  count: number,
  bucketMs: number,
  window: { from: string; to: string },
  through: string
) {
  return roleShares.flatMap(({ role }) =>
    sessionsFor(spec, role, count, bucketMs, window, through).map((session) => ({ session, role }))
  );
}

function markerRows(spec: RowSpec, window: { from: string; to: string }) {
  const start = Date.parse(window.from);
  const span = Date.parse(window.to) - start;
  const seed = hash(spec.key);
  const at = (fraction: number) => new Date(start + Math.round(span * fraction)).toISOString();
  const host = hosts[seed % hosts.length] ?? "legion-box-04";
  const sessionId = `${(seed >>> 0).toString(16).padStart(8, "0")}-imp`;
  return [
    {
      id: `${spec.key}-e7`,
      kind: "pull.opened",
      at: at(0.96),
      label: `Open a pull request for ${spec.key}`,
      href: "https://github.com/example/legion/pull/4821",
      author: { kind: "agent" as const, host, sessionId, role: "implementer" },
    },
    {
      id: `${spec.key}-e6`,
      kind: "comment.created",
      at: at(0.88),
      label: "The numbers look right to me. One wording change and this can merge.",
      author: { kind: "person" as const, name: "a.person@example.com" },
      href: null,
    },
    {
      id: `${spec.key}-e5`,
      kind: "issue.updated",
      at: at(0.74),
      label: "Status changed from In progress to Needs review",
      href: null,
      author: { kind: "agent" as const, host, sessionId, role: "implementer" },
    },
    {
      id: `${spec.key}-e4`,
      kind: "session.compaction",
      at: at(0.62),
      label: "Session compacted after 180 tool calls",
      href: null,
      author: { kind: "agent" as const, host, sessionId, role: "implementer" },
    },
    {
      id: `${spec.key}-e3`,
      kind: "ask.answered",
      at: at(0.41),
      label: "Answered: keep the rolling window as the default",
      href: null,
      author: { kind: "person" as const, name: "a.person@example.com" },
    },
    {
      id: `${spec.key}-e2`,
      kind: "ask.opened",
      at: at(0.33),
      label: "Should the page default to 24 hours or to 7 days?",
      href: null,
      author: { kind: "agent" as const, host, sessionId: `${sessionId}-arc`, role: "architect" },
    },
    {
      id: `${spec.key}-e1`,
      kind: "issue.created",
      at: at(0.05),
      label: `${spec.key} admitted to the queue`,
      href: null,
      author: { kind: "person" as const, name: "a.person@example.com" },
    },
  ];
}

function invalid(message: string) {
  return Response.json({ error: { code: "fixture_request", message } }, { status: 400 });
}

export function demoResponse(
  pathname: string,
  params: URLSearchParams,
  root: string,
  window: { from: string; to: string }
): Response {
  const start = Date.parse(window.from);
  const end = Date.parse(window.to);
  const bucketMs = Math.ceil((end - start) / (maxBuckets * minuteMs)) * minuteMs;
  const count = Math.max(1, Math.ceil((end - start) / bucketMs));
  const through = window.to;
  const specs = specsFor(root);
  const receipt = {
    scope: { kind: "roots", roots: [root] },
    window,
    label: root,
    generation,
    publishedAt: window.to,
    coverage: [
      { source: "read model", host: null, through, state: "complete", detail: null },
      { source: "issue snapshots", host: null, through, state: "complete", detail: null },
      { source: "issue links", host: null, through, state: "complete", detail: null },
      { source: "memberships", host: null, through, state: "complete", detail: null },
      {
        source: "intervals",
        host: hosts[0] ?? "legion-box-04",
        through,
        state: "complete",
        detail: null,
        classifierVersions: ["r6-2026-12-22.2"],
      },
      {
        source: "intervals",
        host: hosts[1] ?? "legion-box-11",
        through,
        state: "complete",
        detail: null,
        classifierVersions: ["r6-2026-12-22.2"],
      },
      { source: "transcripts", host: null, through, state: "complete", detail: null },
    ],
    workRule: "A session's work counts in the issue it was claimed for, for the whole session.",
    dataThrough: through,
    refreshError: null,
  };

  if (pathname === "/api/timeline" && params.get("finished") === "1") {
    if (params.get("generation") !== generation) return invalid("Use the issue's generation.");
    const rows =
      root === "DEMO-2"
        ? []
        : finishedSpecs().map((spec) => issueRow(spec, count, bucketMs, through));
    return Response.json({ receipt, issues: { rows, next: null } });
  }

  if (pathname === "/api/timeline") {
    const rows = specs
      .map((spec) => issueRow(spec, count, bucketMs, through))
      .sort((left, right) => right.timeByPart.work - left.timeByPart.work);
    const density = Array.from({ length: count }, (_, bucket) =>
      rows.reduce((total, row) => total + (row.buckets[bucket] ?? 0), 0)
    );
    const parts = sumParts(rows);
    const sessions = rows.reduce((total, row) => total + row.sessions, 0);
    return Response.json({
      receipt,
      finishedIssues: root === "DEMO-2" ? 0 : finishedTitles.length,
      recordedCompactions: root === "DEMO-2" ? 4 : 41,
      totals: {
        issues: rows.length,
        sessions,
        timeByState: {
          model: Math.round(parts.work * 0.56),
          tool_work: parts.work - Math.round(parts.work * 0.56),
          message_wait: parts.waiting,
          stalled: parts.stalled,
          interrupted: parts.interrupted,
        },
        timeByPart: parts,
        partialWorkSessions: 0,
        activityThrough: through,
      },
      bucketMs,
      density,
      issues: { rows, next: null },
    });
  }

  const key = params.get("issue");
  const spec =
    key === null
      ? undefined
      : (specs.find((row) => row.key === key) ?? finishedSpecs().find((row) => row.key === key));
  if (params.get("generation") !== generation || spec === undefined)
    return invalid("Use a demo issue and its generation.");

  if (pathname === "/api/timeline/roles") {
    const rows = rolesFor(spec, count, bucketMs, through);
    const own = rows.reduce((total, row) => total + row.timeByPart.work, 0);
    return Response.json({
      receipt,
      roles: { rows, next: null },
      total: rows.length,
      issueHours: {
        own: { activeMs: own, sessions: spec.sessions },
        subagents: { activeMs: Math.round(own * 2.4), sessions: spec.sessions * 3 + 2 },
        sharedSessionMs: Math.round(own * 0.08),
      },
    });
  }

  if (pathname === "/api/timeline/sessions") {
    const role = params.get("role") ?? "";
    const rows = sessionsFor(spec, role, count, bucketMs, window, through);
    if (rows.length === 0) return invalid("Use a demo role of this issue.");
    const cursor = params.get("cursor");
    if (cursor !== null && cursor !== "demo-sessions-2")
      return invalid("Use the cursor from the first session page.");
    const page = cursor === null ? rows.slice(0, 8) : rows.slice(8);
    return Response.json({
      receipt,
      sessions: {
        rows: page,
        next: cursor === null && rows.length > 8 ? "demo-sessions-2" : null,
      },
    });
  }

  if (pathname === "/api/timeline/subagents") {
    const host = params.get("host");
    const sessionId = params.get("session");
    const found = allSessions(spec, count, bucketMs, window, through).find(
      ({ session }) => session.host === host && session.sessionId === sessionId
    );
    if (!found) return invalid("Use a demo session of this issue.");
    const seed = hash(`${sessionId}:subagents`);
    const next = random(seed);
    const buckets = found.session.buckets.map((value) =>
      value === 0 ? 0 : Math.max(1, Math.round(value * (1 + next() * 3)))
    );
    return Response.json({
      receipt,
      buckets,
      sessions: Math.max(1, Math.round(buckets.reduce((total, value) => total + value, 0) / 6)),
    });
  }

  if (pathname === "/api/timeline/markers") {
    const filter = params.get("filter") ?? "all";
    const host = params.get("host");
    const rows = markerRows(spec, window).filter((marker) => {
      if (filter === "comments") return marker.kind === "comment.created";
      if (filter === "status") return marker.kind.startsWith("issue.");
      if (filter === "asks") return marker.kind.startsWith("ask.");
      return true;
    });
    const from = params.get("from");
    const to = params.get("to");
    const inWindow =
      from !== null && to !== null
        ? rows.filter(
            (marker) =>
              Date.parse(marker.at) >= Date.parse(from) && Date.parse(marker.at) < Date.parse(to)
          )
        : rows;
    return Response.json({
      receipt,
      markers: { rows: host === null ? inWindow : inWindow.slice(0, 3), next: null },
    });
  }

  if (pathname === "/api/timeline/transcript") {
    const host = params.get("host");
    const sessionId = params.get("session");
    const found = allSessions(spec, count, bucketMs, window, through).find(
      ({ session }) => session.host === host && session.sessionId === sessionId
    );
    if (!found) return invalid("Use a demo session of this issue.");
    const started = Date.parse(found.session.startedAt);
    return Response.json({
      receipt,
      entries: {
        rows: transcriptLines.map((line, index) => ({
          id: `${sessionId}-t${index + 1}`,
          kind: line.kind,
          at: new Date(
            Math.min(Date.parse(found.session.endedAt), started + (index * 7 * hourMs) / 10)
          ).toISOString(),
          text: line.text,
        })),
        next: null,
      },
    });
  }

  return invalid("Unknown demo fixture request.");
}
