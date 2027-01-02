const issue = "TEST-1";
const role = "architect";
const host = "fixture-host";
const sessionId = "fixture-session-00a1b2";
const generation = "fixture-generation";
const generationEnd = "2026-01-02T03:04:00.000Z";
const buckets = [0, 1, 2, 1, 0, 1, 1, 0];
const timeByState = { model: 3_600_000, tool_work: 1_800_000, stalled: 720_000 };
const timeByPart = {
  work: 5_400_000,
  waiting: 0,
  stalled: 720_000,
  interrupted: 0,
  outsideClassifier: 0,
  residualGap: 0,
  unknown: 0,
};
// The busiest rows: 3,584.6 h of work, 15.7 h of unknown time, 1,354 of 2,896 sessions incomplete.
const busyTimeByPart = {
  ...timeByPart,
  work: 12_904_560_000,
  waiting: 3_600_000,
  unknown: 56_520_000,
};
// A root such as TEST-7… or BACKENDS-7… (any project, a number that starts with 7) answers new
// buckets in the same generation after its first overview read, and its first roles read says
// the generation changed, so the page reloads the overview in place.
// Each such root counts its own reads, so a test run that picks a new root starts afresh.
const redrawOverviews = new Map<string, number>();
const redrawRoles = new Map<string, number>();
const nextRead = (reads: Map<string, number>, root: string) => {
  const next = (reads.get(root) ?? 0) + 1;
  reads.set(root, next);
  return next;
};
const longExperimentId = "nightly-boot-matrix-0a1b2c3d4e";

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: Number(process.argv[2]),
  fetch(request) {
    const { pathname, searchParams: params } = new URL(request.url);
    const hours = params.get("hours");
    const requestedFrom = params.get("from");
    const requestedTo = params.get("to");
    if (
      (requestedFrom === null) !== (requestedTo === null) ||
      (hours !== null && (requestedFrom !== null || (hours !== "24" && hours !== "168")))
    )
      return invalid("Supply one valid window selector.");
    const to = requestedTo ?? generationEnd;
    const from =
      requestedFrom ??
      new Date(Date.parse(to) - (hours === "168" ? 168 : 24) * 3_600_000).toISOString();
    const start = Date.parse(from);
    const end = Date.parse(to);
    if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start)
      return invalid("Supply a valid selected window.");
    const bucketMs = Math.ceil((end - start) / buckets.length);
    const experimentIds = params.getAll("experiment");
    if (experimentIds.length)
      return experimentResponse(pathname, params, experimentIds, { from, to }, bucketMs);
    const root = params.get("root");
    const large = root === "TEST-500";
    const member =
      root !== null && /^TEST-5(?:0[1-9]|[1-4]\d|5[01])$/.test(root) ? root : undefined;
    const redrawn = root !== null && /^[A-Z]+-7\d+$/.test(root) ? root : undefined;
    if (root !== issue && root !== "TEST-2" && root !== "TEST-999" && !large && !member && !redrawn)
      return invalid("Supply a fixture root.");
    const related = params.getAll("related");
    if (root === issue && related.length > 0 && related[0] !== "TEST-2")
      return invalid("Supply the related root.");
    const roots = [root, ...related];
    const activityThrough = new Date(start + Math.floor((end - start) / 2)).toISOString();
    const measures = { timeByState, timeByPart, activityThrough, partialWorkSessions: 1 };
    const receipt = {
      scope: { kind: "roots", roots },
      window: { from, to },
      label: roots.join(" + "),
      generation,
      publishedAt: "2026-01-02T03:04:00.000Z",
      coverage: [
        {
          source: "intervals",
          host,
          through: activityThrough,
          state: "partial",
          detail:
            "The host is not current. Classifier versions in this generation: r6-2026-12-22.2.",
          classifierVersions: ["r6-2026-12-22.2"],
        },
      ],
      refreshError: "Fixture refresh failed.",
    };
    if (large && pathname === "/api/timeline") {
      const cursor = params.get("cursor");
      if (cursor !== null && (cursor !== "next-issue" || params.get("generation") !== generation)) {
        return invalid("Use the cursor and generation from the first issue page.");
      }
      const rows = Array.from({ length: cursor ? 1 : 50 }, (_, i) => ({
        key: `TEST-${cursor ? 551 : 501 + i}`,
        title: null,
        status: "todo",
        sessions: 1,
        buckets,
        ...measures,
        marks: [],
      }));
      // Like the real route, a later page has only its rows and the selection's receipt: no
      // totals, no density, and only the read model's coverage line, not the hosts' lines.
      if (cursor)
        return Response.json({
          receipt: {
            ...receipt,
            coverage: [
              { source: "read model", host: null, through: to, state: "complete", detail: null },
            ],
          },
          issues: { rows, next: null },
        });
      return Response.json({
        receipt,
        totals: { ...measures, issues: 51, sessions: 51, partialWorkSessions: 51 },
        bucketMs,
        density: buckets,
        issues: { rows, next: "next-issue" },
      });
    }
    if (member && pathname === "/api/timeline")
      return Response.json({
        receipt,
        totals: { ...measures, issues: 1, sessions: 1 },
        bucketMs,
        density: buckets,
        issues: {
          rows: [
            {
              key: member,
              title: null,
              status: "todo",
              sessions: 1,
              buckets,
              ...measures,
              marks: [],
            },
          ],
          next: null,
        },
      });
    if (redrawn && pathname === "/api/timeline") {
      // Only the row's buckets change. The density, and so every column input, stays the same,
      // so the page keeps each lane and must draw it again from its new data.
      const peak = nextRead(redrawOverviews, redrawn) === 1 ? 2 : 4;
      const lane = buckets.map((sessions) => (sessions === 0 ? 0 : peak));
      return Response.json({
        receipt,
        totals: { ...measures, issues: 1, sessions: 2 },
        bucketMs,
        density: buckets,
        issues: {
          rows: [
            {
              key: redrawn,
              title: "Redraw a changed lane",
              status: "in_progress",
              sessions: 2,
              buckets: lane,
              ...measures,
              marks: [],
            },
          ],
          next: null,
        },
      });
    }
    if (pathname === "/api/timeline")
      return Response.json({
        receipt,
        totals: {
          issues: root === issue ? 1 : 0,
          sessions: root === issue ? 2 : 0,
          ...(root === issue
            ? measures
            : { timeByState: null, timeByPart: null, activityThrough: to, partialWorkSessions: 0 }),
        },
        bucketMs,
        density: root === issue ? buckets : buckets.map(() => 0),
        issues: {
          rows:
            root !== issue
              ? []
              : [
                  {
                    key: issue,
                    title: "Measure browser activity",
                    status: "in_progress",
                    sessions: 2_896,
                    buckets,
                    ...measures,
                    timeByPart: busyTimeByPart,
                    partialWorkSessions: 1_354,
                    marks: [{ bucket: 2, kind: "compaction" }],
                  },
                ],
          next: null,
        },
      });
    if (pathname === "/api/timeline/pull-lines") {
      const target = params.get("session");
      const key = params.get("issue");
      if (params.get("generation") !== generation || (target === null) === (key === null))
        return invalid("Supply the generation and one issue or session.");
      return Response.json(pullLinesResponse(receipt, target, key));
    }
    const row = redrawn ?? issue;
    if (redrawn && pathname === "/api/timeline/roles" && nextRead(redrawRoles, redrawn) === 1)
      return Response.json(
        { error: { code: "stale_generation", message: "The data changed. Reload this view." } },
        { status: 409 }
      );
    if (params.get("generation") !== generation || params.get("issue") !== row)
      return invalid("Use the issue's generation.");
    if (pathname === "/api/timeline/roles")
      return Response.json({
        receipt,
        roles: { rows: [{ role, sessions: 2, buckets, ...measures }], next: null },
        total: 1,
        issueHours: redrawn
          ? {
              own: { activeMs: 3_600_000, sessions: 1 },
              subagents: { activeMs: 1_800_000, sessions: 1 },
              sharedSessionMs: 0,
            }
          : {
              own: { activeMs: hours === "168" ? busyTimeByPart.work : 36_000_000, sessions: 6 },
              subagents:
                hours === "168"
                  ? null
                  : { activeMs: busyTimeByPart.work - 36_000_000, sessions: 1_587 },
              sharedSessionMs: 1_800_000,
            },
      });
    if (pathname === "/api/timeline/sessions" && params.get("role") === role) {
      const cursor = params.get("cursor");
      if (cursor !== null && cursor !== "next-session")
        return invalid("Use the cursor from the first session page.");
      return Response.json({
        receipt,
        sessions: {
          rows: [
            cursor === null
              ? { host, sessionId, title: "Review browser evidence" }
              : { host, sessionId: "fixture-session-00c3d4", title: "Check the second page" },
          ].map((session) => ({
            ...session,
            startedAt: from,
            endedAt: to,
            evidence: ["title"],
            buckets,
            ...measures,
          })),
          next: cursor === null ? "next-session" : null,
        },
      });
    }
    if (pathname === "/api/timeline/markers") {
      if (
        params.has("host") &&
        (params.get("host") !== host || params.get("session") !== sessionId)
      )
        return invalid("Use the full session identity.");
      return Response.json({
        receipt,
        markers: {
          rows: [
            { id: "m1", kind: "compaction", at: from, label: "Fixture compaction", href: null },
            ...[
              ["m2", "comment.created", "The fixture's parser drops the last row."],
              ["m3", "issue.updated", "in_progress"],
              ["m4", "ask.opened", "Which format does the fixture keep?"],
            ].map(([id, kind, label], index) => ({
              id,
              kind,
              at: new Date(start + (index + 1) * 3_600_000).toISOString(),
              label,
              href: null,
            })),
          ],
          next: null,
        },
      });
    }
    if (
      pathname === "/api/timeline/transcript" &&
      params.get("host") === host &&
      params.get("session") === sessionId
    )
      return Response.json({
        receipt,
        entries: {
          rows: [
            { id: "t1", kind: "assistant", at: from, text: "A transcript entry from the fixture." },
          ],
          next: null,
        },
      });
    return invalid("Unknown fixture request.");
  },
});
console.log(`Fixture API at ${server.url}`);

function experimentResponse(
  pathname: string,
  params: URLSearchParams,
  ids: string[],
  window: { from: string; to: string },
  bucketMs: number
) {
  // A 30-character experiment ID tests the phone's first column.
  const id = ids[0] === longExperimentId ? longExperimentId : "Trial-A";
  const role = "worker";
  const host = "experiment-fixture-host";
  const sessionId = "experiment-fixture-session";
  const generation = "fixture-experiment-generation";
  if (
    ids.length !== 1 ||
    ["root", "related", "project", "scope", "issue"].some((key) => params.has(key))
  )
    return invalid("Use only the selected experiment scope.");
  const matches = ids[0] === id;
  const receipt = {
    scope: { kind: "experiments", ids },
    window,
    label: `Experiments: ${ids[0]}`,
    generation,
    publishedAt: "2026-01-02T03:04:00.000Z",
    coverage: [
      { source: "intervals", host, through: window.to, state: "complete", detail: null },
      { source: "experiment membership", host, through: null, state: "unknown", detail: null },
    ],
    refreshError: null,
  };
  const measures = {
    timeByState: matches ? timeByState : null,
    timeByPart: matches ? timeByPart : null,
    activityThrough: window.to,
    partialWorkSessions: 0,
  };
  if (pathname === "/api/timeline")
    return Response.json({
      receipt,
      totals: { issues: 0, experiments: Number(matches), sessions: Number(matches), ...measures },
      bucketMs,
      density: matches ? buckets : buckets.map(() => 0),
      issues: { rows: [], next: null },
      experiments: {
        rows: matches ? [{ id, sessions: 1, buckets, ...measures, marks: [] }] : [],
        next: null,
      },
    });
  if (!matches || params.get("experimentId") !== id || params.get("generation") !== generation)
    return invalid("Use the selected experiment and its generation.");
  if (pathname === "/api/timeline/roles")
    return Response.json({
      receipt,
      roles: { rows: [{ role, sessions: 1, buckets, ...measures }], next: null },
      total: 1,
    });
  if (pathname === "/api/timeline/sessions" && params.get("role") === role)
    return Response.json({
      receipt,
      sessions: {
        rows: [
          {
            host,
            sessionId,
            title: "Review experiment evidence",
            startedAt: window.from,
            endedAt: window.to,
            evidence: ["trial_folder"],
            buckets,
            ...measures,
          },
        ],
        next: null,
      },
    });
  if (
    pathname === "/api/timeline/transcript" &&
    params.get("host") === host &&
    params.get("session") === sessionId
  )
    return Response.json({
      receipt,
      entries: {
        rows: [
          {
            id: "t2",
            kind: "assistant",
            at: window.from,
            text: "A transcript entry from Trial-A.",
          },
        ],
        next: null,
      },
    });
  return invalid("Unknown experiment fixture request.");
}

/** Pull request lines for TEST-1 and for the session that claimed it; none for other targets. */
function pullLinesResponse(receipt: unknown, target: string | null, key: string | null) {
  const own = target === null ? key === issue : target === sessionId;
  const pull = (number: number) => `https://github.com/example/fixture/pull/${number}`;
  const head = (sha: string, number: number) => ({
    sha,
    short: sha.slice(0, 8),
    href: `${pull(number)}/commits/${sha}`,
  });
  const rows = own
    ? [
        {
          repo: "example/fixture",
          number: 41,
          title: "Fail a fixture check",
          titleReason: null,
          href: pull(41),
          issues: [issue],
          state: "open",
          stateReason: null,
          head: head("a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0", 41),
          headReason: null,
          checks: {
            verdict: "failing",
            failing: [{ name: "ci", outcome: "failure", href: `${pull(41)}/checks` }],
            running: [],
            since: "2026-01-02T01:00:00.000Z",
            reason: null,
          },
          approval: {
            verdict: "approved_older",
            by: "fixture-reviewer",
            at: "2026-01-01T23:00:00.000Z",
            commit: "0f1e2d3c",
            href: `${pull(41)}#review`,
            reason: null,
          },
          queue: {
            state: "no_record",
            action: null,
            detail: null,
            since: null,
            sinceReason: null,
            recordedAt: null,
            reason: "No merge queue record is saved for this pull request.",
          },
          reason: null,
        },
      ]
    : [];
  return {
    receipt,
    observedAt: generationEnd,
    target:
      target === null
        ? { kind: "issue", issue: key }
        : {
            kind: "session",
            session: target,
            claims: own ? [{ issue, at: "2026-01-01T20:00:00.000Z" }] : [],
          },
    rule:
      target === null
        ? "Pull requests that Dispatch credits to this issue."
        : "Pull requests that Dispatch credits to the issues this session claimed.",
    notes: [],
    rows,
    next: null,
  };
}

function invalid(message: string) {
  return Response.json({ error: { code: "fixture_request", message } }, { status: 400 });
}
