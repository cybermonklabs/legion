import {
  type PullEvent,
  type PullRow,
  type PullsDetail,
  type PullsList,
  pullOrderSchema,
  pullSortSchema,
  pullStateSchema,
} from "../../../../server/surfaces/pulls/contract";
import { pageSize, type Receipt } from "../../../../shared/contract";

const from = "2026-12-23T16:10:14.000Z";
const to = "2026-12-23T16:10:17.000Z";
const latest = "2026-12-23T21:03:41.187Z";
const early = "2026-12-23T16:10:17.000Z";
const generation = "pulls-fixture-generation";
const repo = "cybermonklabs/legion";
const pullUrl = `https://github.com/${repo}/pull/11101`;
const reviewUrl = `${pullUrl}#pullrequestreview-6482745324`;
const revision = "27a8ac7251ae73fabc2c908096b3b73edbf815a9";
const zero: PullRow["counts"] = {
  reviews: 0,
  decisions: 0,
  attempts: 0,
  requests: 0,
  jobs: 0,
  unresolved: 0,
};
const ordinary: PullRow[] = Array.from({ length: 55 }, (_, i) => ({
  repo,
  number: i + 1,
  title: i === 0 ? "Retain native receipts without a workflow link" : `Ordinary change ${i + 1}`,
  state: i === 1 ? "merged" : "open",
  decision: i === 1 ? "approved" : null,
  updatedAt: i === 0 ? to : from,
  issues: ["TEST-1"],
  counts: i === 0 ? { ...zero, attempts: null, requests: null, unresolved: 1 } : zero,
  failedJobs: i === 0 ? null : 0,
  changesRequested: 0,
}));
const farmRepo = "theorem-labs/vlx-farm";
const farm: PullRow[] = [
  [17, "Records of the delayed timer works", 2, 4],
  [24, "Admit the late rows in the harness", 0, 11],
  [2, "Shared contracts of the row functions", 0, 0],
].map(([number, title, changes, reviews]) => ({
  repo: farmRepo,
  number: Number(number),
  title: String(title),
  state: "open",
  decision: changes ? "changes_requested" : null,
  updatedAt: from,
  issues: ["TEST-3"],
  counts: {
    reviews: Number(reviews),
    decisions: Number(changes),
    attempts: null,
    requests: null,
    jobs: null,
    unresolved: 0,
  },
  failedJobs: null,
  changesRequested: Number(changes),
}));
/** The same pull requests in a scope with no review either. */
const unreviewed: PullRow[] = farm.map((row) => ({
  ...row,
  decision: null,
  issues: ["TEST-4"],
  counts: { ...row.counts, reviews: null, decisions: null },
  changesRequested: null,
}));
const scopeUnknown: Readonly<Record<string, readonly string[]>> = {
  "TEST-3": ["GitHub workflow attempts", "GitHub workflow jobs"],
  "TEST-4": ["GitHub reviews", "GitHub workflow attempts", "GitHub workflow jobs"],
};
/** The Pulls coverage rows, named as the service names them; `unknown` means no record in scope. */
function unitCoverage(unknown: readonly string[]): Receipt["coverage"] {
  return [
    "GitHub reviews",
    "GitHub workflow attempts",
    "GitHub workflow jobs",
    "Unresolved receipts",
  ].map((source) =>
    unknown.includes(source)
      ? { source, host: null, through: null, state: "unknown", detail: "No record in scope." }
      : { source, host: null, through: latest, state: "partial", detail: null }
  );
}
const timed = { at: "2026-12-23T16:10:15.000Z", receivedAt: early, revision };
const events: PullEvent[] = [
  {
    ...timed,
    id: "review:6482745324",
    kind: "review",
    label: "Review by fixture-reviewer",
    outcome: "changes_requested",
    receivedAt: "2026-12-23T16:10:19.827Z",
    url: reviewUrl,
    runId: null,
    attempt: null,
  },
  {
    ...timed,
    id: "decision:6482745324",
    kind: "decision",
    label: "Review by fixture-reviewer",
    outcome: "changes_requested",
    receivedAt: "2026-12-23T16:10:19.827Z",
    url: reviewUrl,
    runId: null,
    attempt: null,
  },
  {
    ...timed,
    id: "attempt:55:2",
    kind: "attempt",
    label: "Browser checks",
    outcome: "failure",
    url: `https://github.com/${repo}/actions/runs/55/attempts/2`,
    runId: "55",
    attempt: 2,
  },
  {
    ...timed,
    id: "job:71",
    kind: "job",
    label: "Browser integration",
    outcome: "timed_out",
    url: `https://github.com/${repo}/actions/runs/55/job/71`,
    runId: "55",
    attempt: 2,
  },
  {
    ...timed,
    id: "attempt:56:1",
    kind: "request",
    label: "Browser checks",
    outcome: "queued",
    at: "2026-12-23T16:10:16.000Z",
    url: `https://github.com/${repo}/actions/runs/56/attempts/1`,
    runId: "56",
    attempt: 1,
  },
  {
    ...timed,
    id: "unresolved:81",
    kind: "unresolved",
    label: "Check run without a job link",
    outcome: "failure",
    at: null,
    url: null,
    revision: null,
    runId: null,
    attempt: null,
  },
];

const listIdentifiers = ["q", "state", "sort", "order", "observedAt"] as const;
const detailIdentifiers = ["repo", "number", "observedAt"] as const;
const selectionNames = ["root", "related", "project", "scope", "hours", "from", "to"];
/** The fields each route declares; the service refuses any other field with a 400. */
const accepted: Readonly<Record<string, readonly string[]>> = {
  "/api/pulls": [...selectionNames, ...listIdentifiers, "cursor", "generation"],
  "/api/pulls/detail": [...selectionNames, ...detailIdentifiers, "cursor", "generation"],
};

function error(message: string, status = 400, code = "fixture_request") {
  return Response.json({ error: { code, message } }, { status });
}

function cursor(params: URLSearchParams, names: readonly string[], offset: number) {
  const identity = names.map((name) => params.get(name));
  return Buffer.from(JSON.stringify({ generation, identity, offset })).toString("base64url");
}

/** The shared pager's rules: another generation is 409, other identifiers are 400. */
function offsetOf(params: URLSearchParams, names: readonly string[], stale: boolean) {
  const token = params.get("cursor");
  if (token === null) return 0;
  if (stale || params.get("generation") !== generation)
    return error("The data changed. Reload this view.", 409, "stale_generation");
  const value: unknown = JSON.parse(Buffer.from(token, "base64url").toString());
  const identity = names.map((name) => params.get(name));
  if (
    typeof value !== "object" ||
    value === null ||
    !("offset" in value) ||
    typeof value.offset !== "number" ||
    !("identity" in value) ||
    JSON.stringify(value.identity) !== JSON.stringify(identity)
  )
    return error("The cursor belongs to another request.", 400, "invalid_cursor");
  return value.offset;
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: Number(process.argv[2] ?? 0),
  fetch(request) {
    const { pathname, searchParams: params } = new URL(request.url);
    const fields = accepted[pathname];
    if (!fields) return error("Unknown fixture route.", 404);
    const unsupported = [...params.keys()].find((name) => !fields.includes(name));
    if (unsupported) return error(`Remove the unsupported query parameter: ${unsupported}.`);
    const root = params.get("root");
    const rolling = params.get("hours") === "24" && !params.has("from") && !params.has("to");
    if (!rolling && (params.get("from") !== from || params.get("to") !== to || params.has("hours")))
      return error("The browser changed the pinned activity window.");
    if (root === "TEST-1" && params.getAll("related").join() !== "TEST-2")
      return error("The browser lost the related root.");
    if (!root || !["TEST-1", "TEST-3", "TEST-4", "TEST-400", "TEST-409", "TEST-999"].includes(root))
      return error("Use a fixture root.");
    const observedAt = params.get("observedAt") ?? latest;
    if (observedAt !== early && observedAt !== latest) return error("Use a fixture cutoff.");
    const arrived = observedAt === latest;
    const receipt: Receipt = {
      scope: { kind: "roots", roots: root === "TEST-1" ? [root, "TEST-2"] : [root] },
      window: { from, to },
      label: root === "TEST-1" ? "TEST-1 + TEST-2" : root,
      generation,
      publishedAt: latest,
      coverage: [
        { source: "GitHub", host: null, through: latest, state: "partial", detail: null },
        ...unitCoverage(scopeUnknown[root] ?? []),
      ],
      refreshError: null,
    };
    const pull: PullRow = {
      repo,
      number: 11101,
      title: "Repair dispatch receipt clocks across related issue scopes",
      state: "draft",
      decision: arrived ? "changes_requested" : null,
      updatedAt: from,
      issues: ["TEST-2"],
      counts: {
        reviews: Number(arrived),
        decisions: Number(arrived),
        attempts: 1,
        requests: 1,
        jobs: 1,
        unresolved: 1,
      },
      failedJobs: 1,
      changesRequested: arrived ? 1 : null,
    };

    if (pathname === "/api/pulls/detail") {
      if (
        params.get("generation") !== generation ||
        params.get("repo") !== repo ||
        params.get("number") !== "11101" ||
        !params.has("observedAt")
      )
        return error("Use the list's repository, pull number, generation, and cutoff.");
      if (root !== "TEST-1")
        return error(
          "This pull request has no credit in the selected scope.",
          404,
          "pull_not_found"
        );
      const offset = offsetOf(params, detailIdentifiers, false);
      if (offset instanceof Response) return offset;
      const matching = events.filter((event) => event.receivedAt <= observedAt);
      const page = 3;
      return Response.json({
        receipt,
        observedAt,
        pull,
        events: matching.slice(offset, offset + page),
        next:
          offset + page < matching.length ? cursor(params, detailIdentifiers, offset + page) : null,
      } satisfies PullsDetail);
    }
    const sort = pullSortSchema.safeParse(params.get("sort"));
    const order = pullOrderSchema.safeParse(params.get("order"));
    const state = params.get("state");
    if (!sort.success || !order.success) return error("Supply a sort and an order.");
    if (state !== null && !pullStateSchema.safeParse(state).success)
      return error("Use a pull request state.");
    const offset = offsetOf(params, listIdentifiers, root === "TEST-409");
    if (offset instanceof Response) return offset;
    const q = params.get("q")?.toLowerCase() ?? "";
    const direction = order.data === "asc" ? 1 : -1;
    const scoped =
      root === "TEST-999"
        ? []
        : root === "TEST-3"
          ? farm
          : root === "TEST-4"
            ? unreviewed
            : [...ordinary, pull];
    const matching = scoped.filter(
      (row) =>
        (!state || state === row.state) &&
        (!q || `${row.repo}#${row.number} ${row.title ?? ""}`.toLowerCase().includes(q))
    );
    matching.sort((a, b) => {
      const rank =
        sort.data === "reviews"
          ? (a.changesRequested ?? -1) - (b.changesRequested ?? -1)
          : sort.data === "checks"
            ? (a.failedJobs ?? -1) - (b.failedJobs ?? -1)
            : sort.data === "name"
              ? a.number - b.number
              : String(a.updatedAt).localeCompare(String(b.updatedAt));
      return rank * direction || a.number - b.number;
    });
    const rows = matching.slice(offset, offset + pageSize);
    return Response.json({
      receipt,
      observedAt,
      total: matching.length,
      rows: root === "TEST-400" ? [{ ...pull, failedJobs: "1" } as unknown as PullRow] : rows,
      next:
        offset + pageSize < matching.length
          ? cursor(params, listIdentifiers, offset + pageSize)
          : null,
    } satisfies PullsList);
  },
});
console.log(`Pull requests fixture API at ${server.url}`);
