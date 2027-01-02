import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { mkdtempSync, rmdirSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createHandler } from "../http";
import { openModel } from "../model";
import { migrations as overviewMigrations, routes as overviewRoutes } from "../surfaces/overview";
import { type Checkin, checkinSchema } from "../surfaces/overview/checkin/contract";
import { type Overview, overviewSchema } from "../surfaces/overview/contract";
import { workRefresh } from "../surfaces/overview/work";
import { openPrerequisites, readStudy } from "../surfaces/overview/work/read";
import {
  workCommentChangesSql,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotChangesSql,
  workSnapshotsSql,
} from "../surfaces/overview/work/source";
import { migrations as pullsMigrations } from "../surfaces/pulls";
import { migrations as timelineMigrations } from "../surfaces/timeline/storage";
import { createIssueTreeSource, type IssueTreeSource } from "./issue-tree";
import type { StoreReader } from "./store";
import type { Sources } from "./types";

const from = Date.UTC(2025, 1, 1);
const to = Date.UTC(2025, 1, 2);
const observedAt = to + 1_000;
const firstCut = { from, to, observedAt };
const secondCut = { from, to: to + 60_000, observedAt: observedAt + 60_000 };
const project = "LANTERN";
const root = "LANTERN-1";
const direct = "LANTERN-2";
const deeper = "LANTERN-3";
const lifeOnly = "LANTERN-4";
const withheld = "LANTERN-5";

function originalIssue(key: string, ancestors: string[]) {
  return { key, project, title: `Fixture ${key}`, status: "todo", ancestors };
}

function snapshot(
  key: string,
  event: number,
  ancestors: string[],
  status: string,
  blockers: string[] = [],
  priority: number | null = null
) {
  const issue = originalIssue(key, ancestors);
  return {
    ...issue,
    event: String(event),
    at: from,
    observedAt: from,
    type: "issue.created",
    status,
    owner: null,
    priority,
    resolvedPriority: null,
    claimed: false,
    blockers,
    labels: [],
  };
}

const sourceIssues = [
  { ...originalIssue(root, []), parent: null },
  { ...originalIssue(direct, []), parent: root },
  { ...originalIssue(deeper, []), parent: direct, status: "done" },
  { ...originalIssue(lifeOnly, []), parent: direct },
];

type TreeScope = { root?: string; related?: string; project?: string };
type RefreshAndRead = {
  db: Database;
  refresh: (cut: typeof firstCut) => Promise<unknown>;
  read: (cut: typeof firstCut, scope?: TreeScope) => Promise<Overview>;
  checkin: (cut: typeof firstCut, scope?: TreeScope) => Promise<Checkin>;
};

async function withTree(
  cutParent: boolean,
  issueTree: IssueTreeSource | undefined,
  run: (fixture: RefreshAndRead) => Promise<void>,
  {
    directSnapshot,
    blockers = {},
    statuses = {},
    priorities = {},
  }: {
    directSnapshot?: string;
    blockers?: Record<string, string[]>;
    statuses?: Record<string, string>;
    priorities?: Record<string, number>;
  } = {}
) {
  const sources: Sources = {
    async *issues() {
      yield originalIssue(root, []);
      yield {
        ...originalIssue(direct, [root]),
        ...(directSnapshot ? { order: { newest: directSnapshot, snapshot: directSnapshot } } : {}),
      };
      yield originalIssue(deeper, []);
      if (cutParent) yield originalIssue(withheld, [root]);
    },
    issueTree,
    async visibleProjects() {
      return [{ project, issueKey: root }];
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      throw new Error("An issue count must use published data.");
    },
  };
  const workStore: StoreReader = async function* (sql, _params, decode) {
    if (sql === workCommentsSql || sql === workCommentChangesSql || sql === workSnapshotChangesSql)
      return;
    if (sql === workSnapshotsSql) {
      const stored = (key: string, event: number, ancestors: string[], status: string) =>
        decode(
          snapshot(key, event, ancestors, statuses[key] ?? status, blockers[key], priorities[key])
        );
      yield stored(root, 1, [], "todo");
      yield stored(direct, 2, [root], "todo");
      yield stored(deeper, 3, [], "done");
      if (cutParent) yield stored(withheld, 4, [root], "todo");
      return;
    }
    if (sql !== workLivesSql && sql !== workLivesKeyedSql)
      throw new Error("Unexpected Overview source query.");
    yield decode({
      key: lifeOnly,
      project,
      title: "Replace the relay",
      labels: [],
      filedAt: from,
      statusAt: [from],
      statusTo: ["backlog"],
      assigneeAt: [],
      assigneeTo: [],
      blockedAt: [],
      blockedBy: [],
    });
  };
  const model = openModel(":memory:", [
    ...pullsMigrations,
    ...timelineMigrations,
    ...overviewMigrations,
  ]);
  try {
    const signal = new AbortController().signal;
    const requestStore: StoreReader = () => {
      throw new Error("An Overview request must not query the store.");
    };
    const handle = createHandler(overviewRoutes({ model, sources, store: requestStore }));
    const responseAt = async (path: string, cut: typeof firstCut, scope: TreeScope = { root }) => {
      const request = new URL(`http://localhost/api/overview${path}`);
      if (scope.root) request.searchParams.set("root", scope.root);
      if (scope.related) request.searchParams.set("related", scope.related);
      if (scope.project) request.searchParams.set("project", scope.project);
      request.searchParams.set("from", new Date(cut.from).toISOString());
      request.searchParams.set("to", new Date(cut.to).toISOString());
      if (cut.observedAt < (model.current()?.observedAt ?? 0))
        request.searchParams.set("observedAt", new Date(cut.observedAt).toISOString());
      const response = await handle(
        new Request(request, { headers: { "Tailscale-User-Login": "reader@example.test" } })
      );
      expect(response.status).toBe(200);
      return response.json();
    };
    await run({
      db: model.db,
      refresh: (cut) => model.refresh(sources, cut, signal, workRefresh(workStore)),
      async read(cut, scope) {
        return overviewSchema.parse(await responseAt("", cut, scope));
      },
      async checkin(cut, scope) {
        return checkinSchema.parse(await responseAt("/checkin", cut, scope));
      },
    });
  } finally {
    model.close();
  }
}

async function readTree(cutParent: boolean): Promise<Overview> {
  let result: Overview | undefined;
  await withTree(
    cutParent,
    async () => ({
      state: cutParent ? "partial" : "complete",
      checkpoint: cutParent ? null : { to, observedAt, cursor: 71, visibilityEpoch: "fixture" },
      base: null,
      issues: [
        ...sourceIssues,
        ...(cutParent
          ? [{ ...originalIssue(withheld, []), parent: root, withheld: ["payload.parent"] }]
          : []),
      ],
      removed: [],
    }),
    async ({ refresh, read }) => {
      await refresh(firstCut);
      result = await read(firstCut);
    }
  );
  if (result === undefined) throw new Error("Overview did not return a result.");
  return result;
}

test("Overview counts the direct, deeper and life-only issues in the authorized historical tree", async () => {
  const result = await readTree(false);
  expect(result.activity.issues).toBe(4);
  expect(result.work.counts).toMatchObject({ total: 4, open: 3, done: 1 });
  expect(result.work.issues.rows.find(({ key }) => key === "LANTERN-4")).toMatchObject({
    status: "backlog",
    title: "Replace the relay",
  });
});

test("Overview keeps proved descendants when the historical parent is withheld", async () => {
  const result = await readTree(true);
  expect(result.work.counts).toMatchObject({ total: 4, open: 3, done: 1 });
  expect(result.work.issues.rows.map(({ key }) => key).sort()).toEqual([
    "LANTERN-1",
    "LANTERN-2",
    "LANTERN-4",
  ]);
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "issue tree", state: "partial", detail: expect.any(String) })
  );
  expect(JSON.stringify(result)).not.toContain("LANTERN-5");
});

async function withNativeTree(
  readNext: "unchanged" | "store denies" | "unavailable",
  run: (source: IssueTreeSource) => Promise<void>
) {
  const folder = mkdtempSync(join(tmpdir(), "activity-tree-route-"));
  const tokenPath = join(folder, "token");
  writeFileSync(tokenPath, "fixture-token", { mode: 0o600 });
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      if (
        request.headers.get("Authorization") !== "Bearer fixture-token" ||
        url.pathname !== "/api/v2/issues" ||
        url.searchParams.get("project") !== project
      )
        return new Response(null, { status: 403 });
      const asOf = url.searchParams.get("as_of");
      if (asOf !== "2025-02-01T23:59:59.999999Z" && asOf !== "2025-02-02T00:00:59.999999Z")
        return new Response(null, { status: 400 });
      if (readNext === "unavailable" && asOf === "2025-02-02T00:00:59.999999Z")
        return new Response(null, { status: 503 });
      const issues = url.searchParams.has("updated_from")
        ? []
        : [
            ...sourceIssues,
            ...(readNext === "store denies"
              ? [{ ...originalIssue(withheld, []), parent: root }]
              : []),
          ].map(({ key, title, status, parent }) => ({
            key,
            title,
            status,
            parent,
            created_at: "2025-01-22T00:00:00Z",
          }));
      return Response.json(
        { items: issues, limit: 250, offset: 0, total: issues.length, next: null },
        { headers: { "Dispatch-As-Of": asOf } }
      );
    },
  });
  const store: StoreReader = async function* (_sql, params, decode) {
    if (Array.isArray(params.projects)) {
      yield decode({ key: root, project });
    } else if (Array.isArray(params.keys)) {
      for (const key of params.keys) {
        if (key === withheld && readNext === "store denies" && params.to === secondCut.to) continue;
        yield decode({ key, project });
      }
    } else {
      throw new Error("Unexpected native authorization query.");
    }
  };
  try {
    const source = createIssueTreeSource(
      { ACTIVITY_DISPATCH_URL: server.url.href, ACTIVITY_DISPATCH_TOKEN_FILE: tokenPath },
      store
    );
    if (!source) throw new Error("The fixture needs a native source.");
    await run(source);
  } finally {
    await server.stop(true);
    unlinkSync(tokenPath);
    rmdirSync(folder);
  }
}

test("an unchanged native-only child remains visible in Overview at the next cut", async () => {
  await withNativeTree("unchanged", (source) =>
    withTree(false, source, async ({ refresh, read }) => {
      await refresh(firstCut);
      const initial = await read(firstCut);
      expect(initial.work.issues.rows.some(({ key }) => key === "LANTERN-4")).toBe(true);
      await refresh(secondCut);
      const next = await read(secondCut);
      expect(next.receipt.surfaceData).toBeUndefined();
      expect(next.work.issues.rows.find(({ key }) => key === "LANTERN-4")).toMatchObject({
        status: "backlog",
        title: "Replace the relay",
      });
      expect(next.work.counts).toMatchObject({ total: 4, open: 3, done: 1 });
    })
  );
});

/** A partial tree read of the root and its direct child, the child under `parent`. */
function limitedTree(parent: string, reason?: "limit"): IssueTreeSource {
  return async () => ({
    state: "partial",
    ...(reason && { reason }),
    checkpoint: null,
    base: null,
    issues: [
      { ...originalIssue(root, []), parent: null },
      { ...originalIssue(direct, []), parent },
    ],
    removed: [],
  });
}

/**
 * The stored tree reason and the receipt detail of each broad scope, after checking that each
 * broad figure counts only the two verified keys and carries the receipt's partial-tree detail.
 */
async function readLimitedTree(parent: string, reason?: "limit") {
  let stored: string | null | undefined;
  const details: string[] = [];
  await withTree(true, limitedTree(parent, reason), async ({ db, refresh, read, checkin }) => {
    await refresh(firstCut);
    stored = db
      .query<{ reason: string | null }, []>("SELECT reason FROM issue_tree_read")
      .get()?.reason;
    for (const scope of [{ project }, {}]) {
      const overview = await read(firstCut, scope);
      expect(overview.work.issues.rows.map(({ key }) => key).sort()).toEqual([root, direct]);
      expect(overview.activity.issues).toBe(2);
      const tree = overview.receipt.coverage.find(({ source }) => source === "issue tree");
      expect(tree?.state).toBe("partial");
      const detail = tree?.detail;
      if (typeof detail !== "string") throw new Error("The partial tree has no receipt detail.");
      details.push(detail);
      const partial = { state: "partial", detail: expect.stringContaining(detail) };
      expect(overview.claims.issues).toMatchObject(partial);
      const check = await checkin(firstCut, scope);
      expect(check.claims.finished).toMatchObject(partial);
      expect(check.claims.records).toMatchObject(partial);
      const published = JSON.stringify({ overview, check });
      for (const unverified of [deeper, withheld]) expect(published).not.toContain(unverified);
    }
  });
  return { stored, details };
}

test("project and all-project figures keep only the verified keys of a tree cut at its read limit", async () => {
  const limited = await readLimitedTree(root, "limit");
  const unresolved = await readLimitedTree(withheld, "limit");
  const references = await readLimitedTree(withheld);
  expect([limited.stored, unresolved.stored, references.stored]).toEqual([
    "limit",
    "limit",
    "references",
  ]);
  expect(new Set([...limited.details, ...unresolved.details]).size).toBe(1);
  expect(references.details).not.toContain(limited.details[0]);
});

test("Overview masks historical work fields omitted by the current native issue tree", async () => {
  await withTree(
    false,
    async () => ({
      state: "partial",
      reason: "visibility",
      checkpoint: null,
      base: null,
      issues: [
        ...sourceIssues.filter(({ key }) => key !== direct),
        {
          ...originalIssue(direct, []),
          parent: root,
          title: null,
          status: null,
          withheld: ["payload.title", "payload.status"],
        },
      ],
      removed: [],
    }),
    async ({ refresh, read }) => {
      await refresh(firstCut);
      for (const scope of [{ root }, { project }, {}]) {
        const overview = await read(firstCut, scope);
        const row = overview.work.issues.rows.find(({ key }) => key === direct);
        expect(row).toMatchObject({ title: null, status: null, group: "rest" });
        expect(overview.work.counts?.unknown).toBe(1);
        expect(overview.work.history?.points.at(-1)).toMatchObject({
          done: overview.work.counts?.done,
          unknown: overview.work.counts?.unknown,
        });
      }
    }
  );
});

test("Overview and the Check-in hold show only freshly authorized prerequisites and their fields", async () => {
  await withTree(
    true,
    async () => ({
      state: "partial",
      reason: "visibility",
      checkpoint: null,
      base: null,
      issues: sourceIssues.map((issue) => {
        if (issue.key === deeper)
          return {
            ...issue,
            title: null,
            status: null,
            withheld: ["payload.title", "payload.status"],
          };
        // The prerequisite chain starts at `direct`, and `root` waits on the open life-only issue.
        if (issue.key === direct) return { ...issue, title: null, withheld: ["payload.title"] };
        if (issue.key === root) return { ...issue, status: null, withheld: ["payload.status"] };
        return issue;
      }),
      removed: [],
    }),
    async ({ db, refresh, read }) => {
      await refresh(firstCut);
      for (const scope of [{ root }, { project }, {}]) {
        const overview = await read(firstCut, scope);
        const row = overview.work.issues.rows.find(({ key }) => key === direct);
        expect(row?.prerequisites).toEqual([
          expect.objectContaining({ key: deeper, title: null, status: null, state: "unknown" }),
        ]);
        expect(overview.work.counts).toMatchObject({ blocked: 0, unresolved: 1 });
        expect(overview.work.prerequisiteChain).toEqual([
          expect.objectContaining({ key: direct, title: null }),
          expect.objectContaining({ key: deeper, title: null, status: null }),
        ]);
        const published = JSON.stringify(overview);
        expect(published).not.toContain(withheld);
        for (const key of [direct, deeper])
          expect(published).not.toContain(originalIssue(key, []).title);
      }
      const held = openPrerequisites(db, [direct, root], firstCut.to, firstCut.observedAt);
      expect([...held.keys()]).toEqual([]);
    },
    { blockers: { [direct]: [deeper, withheld], [root]: [lifeOnly] } }
  );
});

test("Overview cannot recover a key its independent Store authorization withholds", async () => {
  await withNativeTree("store denies", (source) =>
    withTree(
      true,
      (cut, _previous, signal) => source(cut, null, signal),
      async ({ refresh, read }) => {
        await refresh(firstCut);
        const initial = await read(firstCut);
        expect(initial.work.issues.rows.some(({ key }) => key === withheld)).toBe(true);
        expect(initial.receipt.coverage).toContainEqual(
          expect.objectContaining({ source: "issue tree", state: "complete" })
        );
        await refresh(secondCut);
        const result = await read(secondCut);
        expect(result.work.issues.rows.map(({ key }) => key).sort()).toEqual([
          "LANTERN-1",
          "LANTERN-2",
          "LANTERN-4",
        ]);
        expect(result.work.counts).toMatchObject({ total: 4, open: 3, done: 1 });
        expect(result.receipt.coverage).toContainEqual(
          expect.objectContaining({
            source: "issue tree",
            state: "partial",
          })
        );
        const deniedRoot = await read(secondCut, { root: withheld });
        expect(deniedRoot.work.issues.rows).toEqual([]);
        for (const scope of [{ project }, {}]) {
          const broad = await read(secondCut, scope);
          expect(JSON.stringify(broad)).not.toContain("LANTERN-5");
          expect(broad.receipt.coverage).toContainEqual(
            expect.objectContaining({ source: "issue tree", state: "partial" })
          );
          expect(broad.claims.issues.state).toBe("partial");
        }
      }
    )
  );
});

test("a failed native refresh leaves issue-scoped figures unknown", async () => {
  await withNativeTree("unavailable", (source) =>
    withTree(false, source, async ({ refresh, read, checkin }) => {
      await refresh(firstCut);
      const scopes = [{ root }, { project }, {}];
      for (const scope of scopes) {
        const initial = await read(firstCut, scope);
        expect(initial.activity.issues).toBe(sourceIssues.length);
      }
      await refresh(secondCut);
      for (const scope of scopes) {
        const failed = await read(secondCut, scope);
        expect(failed.receipt.coverage).toContainEqual(
          expect.objectContaining({ source: "issue tree", state: "unknown" })
        );
        expect(failed.claims.issues.state).toBe("unknown");
        const gap = failed.receipt.coverage.find(({ source }) => source === "issue tree")?.detail;
        expect(gap).toBeString();
        expect(failed.work.claims.shouldMove).toMatchObject({ state: "unknown", detail: gap });
        const check = await checkin(secondCut, scope);
        for (const key of ["finished", "records", "merged", "openPulls", "production"] as const) {
          expect(check.claims[key]).toMatchObject({ state: "unknown", detail: gap });
        }
        expect(check.counts).toBeNull();
        expect(check.pullCounts).toBeNull();
        expect(failed.work.history).toBeNull();
      }
    })
  );
});

test("a same-epoch tree delta retains its authorized native-only child", async () => {
  await withTree(
    false,
    async (cut, previous) => ({
      state: "complete",
      checkpoint: { ...cut, cursor: cut.to, visibilityEpoch: "fixture-epoch" },
      base: previous?.cursor ?? null,
      issues: previous === null ? sourceIssues : [],
      removed: [],
    }),
    async ({ refresh, read }) => {
      await refresh(firstCut);
      await refresh(secondCut);
      const result = await read(secondCut);
      expect(result.work.issues.rows.some(({ key }) => key === "LANTERN-4")).toBe(true);
      expect(result.work.counts).toMatchObject({ total: 4, open: 3, done: 1 });
    }
  );
});

test("Overview uses the snapshot tree and its receipt when no historical issue reader is configured", async () => {
  await withTree(true, undefined, async ({ refresh, read }) => {
    await refresh(firstCut);
    const result = await read(firstCut);
    expect(result.work.issues.rows.map(({ key }) => key).sort()).toEqual([
      "LANTERN-1",
      "LANTERN-2",
      "LANTERN-5",
    ]);
    // Without a tree read, the issue-snapshot receipt alone says whether the tree is complete.
    const sources = result.receipt.coverage.map(({ source }) => source);
    expect(sources).toContain("issue snapshots");
    expect(sources).not.toContain("issue tree");
  });
});

test("an earlier Overview window withholds the edge from a later reparent", async () => {
  const directSnapshot = `${String(from).padStart(15, "0")}${"2".padStart(20, "0")}${String(from).padStart(15, "0")}`;
  await withTree(
    true,
    async (cut) => ({
      state: "complete",
      checkpoint: { ...cut, cursor: cut.to, visibilityEpoch: "fixture-epoch" },
      base: null,
      issues: [
        ...sourceIssues.map((issue) =>
          issue.key === direct && cut.to === secondCut.to ? { ...issue, parent: withheld } : issue
        ),
        { ...originalIssue(withheld, []), parent: null },
      ],
      removed: [],
    }),
    async ({ db, refresh, read }) => {
      await refresh(firstCut);
      await refresh(secondCut);
      const saved = db.query<{ snapshot_event: string | null }, [string]>(
        "SELECT snapshot_event FROM issue_events WHERE issue_key = ?"
      );
      expect(saved.get(direct)).toEqual({ snapshot_event: directSnapshot });
      expect(saved.get(deeper)).toBeNull();
      const latest = await read(secondCut, { root: withheld });
      expect(latest.work.issues.rows.map(({ key }) => key).sort()).toEqual([
        direct,
        lifeOnly,
        withheld,
      ]);
      expect(latest.work.counts).toMatchObject({ total: 4, open: 3, done: 1 });
      expect(latest.receipt.coverage).toContainEqual(
        expect.objectContaining({ source: "issue tree", state: "complete" })
      );
      const earlier = await read(firstCut, { root: withheld });
      expect(earlier.work.issues.rows.map(({ key }) => key)).toEqual(["LANTERN-5"]);
      expect(earlier.receipt.coverage).toContainEqual(
        expect.objectContaining({
          source: "issue tree",
          state: "partial",
          detail: expect.any(String),
        })
      );
      const detail = earlier.receipt.coverage.find(({ source }) => source === "issue tree")?.detail;
      for (const issue of [direct, deeper, lifeOnly]) expect(detail).toContain(issue);

      const exactWithMissingRoot = await read(secondCut, { root: withheld, related: "LANTERN-99" });
      const exactCoverage = exactWithMissingRoot.receipt.coverage.find(
        ({ source }) => source === "issue tree"
      );
      expect(exactCoverage?.state).toBe("partial");
      expect(exactCoverage?.detail).toContain(deeper);
      expect(exactCoverage?.detail).not.toContain(direct);
    },
    { directSnapshot }
  );
});

test("Overview names the requested root that the authorized tree cannot confirm", async () => {
  const missing = "LANTERN-99";
  await withTree(
    false,
    async (cut) => ({
      state: "complete",
      checkpoint: { ...cut, cursor: cut.to, visibilityEpoch: null },
      base: null,
      issues: sourceIssues,
      removed: [],
    }),
    async ({ refresh, read }) => {
      await refresh(firstCut);
      const proven = await read(firstCut);
      const mixed = await read(firstCut, { root, related: missing });
      expect(mixed.activity.issues).toBe(proven.activity.issues);
      expect(mixed.work.issues.rows.map(({ key }) => key)).toEqual(
        proven.work.issues.rows.map(({ key }) => key)
      );
      const coverage = mixed.receipt.coverage.find(({ source }) => source === "issue tree");
      expect(coverage?.state).toBe("partial");
      expect(coverage?.detail).toContain(missing);
    }
  );
});

const scopes = ["root", "project", "all"] as const;
type Lantern3Tree = "shown" | "statusWithheld" | "excluded";

/**
 * The Overview of each scope, and the keys of the forecast study at the cut (of every issue, and of
 * the issues of LANTERN-1's project), when LANTERN-3 has `snapshotStatus` in its own record and the
 * complete current tree shows it, withholds its status or excludes it. `fixture` sets the other
 * stored fields, as `withTree` takes them.
 */
async function readLantern3(
  snapshotStatus: string,
  tree: Lantern3Tree,
  fixture: { blockers?: Record<string, string[]>; priorities?: Record<string, number> }
) {
  let result:
    | {
        overviews: Record<(typeof scopes)[number], Overview>;
        study: Record<"all" | "project", string[]>;
      }
    | undefined;
  await withTree(
    false,
    async (cut) => ({
      state: "complete",
      checkpoint: { ...cut, cursor: cut.to, visibilityEpoch: null },
      base: null,
      issues: sourceIssues.map((issue) =>
        issue.key === deeper && tree === "statusWithheld"
          ? { ...issue, status: null, withheld: ["payload.status"] }
          : issue
      ),
      removed: tree === "excluded" ? [deeper] : [],
    }),
    async ({ db, refresh, read }) => {
      await refresh(firstCut);
      const studyKeys = (keys?: string[]) =>
        readStudy(db, firstCut.to, firstCut.observedAt, keys).map(({ key }) => key);
      result = {
        overviews: {
          root: await read(firstCut, { root }),
          project: await read(firstCut, { project }),
          all: await read(firstCut, {}),
        },
        study: { all: studyKeys(), project: studyKeys([root]) },
      };
    },
    { ...fixture, statuses: { [deeper]: snapshotStatus } }
  );
  return result ?? expect.unreachable("The fixture read no Overview");
}

/**
 * The open work of each scope when LANTERN-3, critical and unclaimed, has `snapshotStatus` in its
 * own record, and the complete current tree shows or withholds its status.
 */
async function readCriticalWork(snapshotStatus: string, withholdStatus: boolean) {
  const { overviews } = await readLantern3(
    snapshotStatus,
    withholdStatus ? "statusWithheld" : "shown",
    { priorities: { [deeper]: 0 } }
  );
  return { root: overviews.root.work, project: overviews.project.work, all: overviews.all.work };
}

test("the should-move card leaves out an issue whose status the tree withholds, whatever that status is", async () => {
  const hiddenDone = await readCriticalWork("done", true);
  const hiddenOpen = await readCriticalWork("todo", true);
  const shownDone = await readCriticalWork("done", false);
  const shownOpen = await readCriticalWork("todo", false);
  const keys = (work: Overview["work"]) => work.shouldMove.rows.map(({ key }) => key);
  for (const scope of scopes) {
    const shown = shownDone[scope];
    const count = shown.shouldMove.count ?? expect.unreachable("The card has no count");
    expect(keys(shown)).not.toContain(deeper);
    // The fixture can put the issue on the card: open with its status shown, it is there.
    expect(keys(shownOpen[scope])).toContain(deeper);
    expect(shownOpen[scope].shouldMove.count).toBe(count + 1);
    expect(shown.shouldMove.statusWithheld).toBe(0);
    for (const hidden of [hiddenDone[scope], hiddenOpen[scope]]) {
      expect(keys(hidden)).not.toContain(deeper);
      expect(hidden.shouldMove.count).toBe(count);
      expect(hidden.shouldMove.unclaimed).toBe(shown.shouldMove.unclaimed);
      expect(hidden.shouldMove.statusWithheld).toBe(1);
      expect(hidden.claims.shouldMove.detail).not.toBe(shown.claims.shouldMove.detail);
    }
    // Neither the card nor its claim tells the withheld status.
    expect(hiddenOpen[scope].shouldMove).toEqual(hiddenDone[scope].shouldMove);
    expect(hiddenOpen[scope].claims.shouldMove).toEqual(hiddenDone[scope].claims.shouldMove);
  }
});

test("no open-work figure tells the status of an issue that the tree withholds or excludes", async () => {
  // LANTERN-2 waits on LANTERN-3, and all three are critical and unclaimed, so whether LANTERN-2
  // is on the should-move card turns on LANTERN-3's status.
  const fixture = {
    blockers: { [direct]: [deeper] },
    priorities: { [root]: 0, [direct]: 0, [deeper]: 0 },
  };
  const read = (snapshotStatus: string, tree: Lantern3Tree) =>
    readLantern3(snapshotStatus, tree, fixture);
  const shownDone = await read("done", "shown");
  const shownOpen = await read("todo", "shown");
  // The fixture can tell the status: shown, each open-work figure differs with it, and the open
  // issue is in the forecast study.
  const figures = ["counts", "issues", "prerequisiteChain", "history", "forecast", "shouldMove"];
  for (const scope of scopes)
    for (const figure of figures as (keyof Overview["work"])[])
      expect(shownOpen.overviews[scope].work[figure]).not.toEqual(
        shownDone.overviews[scope].work[figure]
      );
  expect(shownOpen.study.all).toContain(deeper);
  expect(shownOpen.study.project).toContain(deeper);
  for (const tree of ["statusWithheld", "excluded"] as const) {
    const done = await read("done", tree);
    const open = await read("todo", tree);
    for (const scope of scopes) {
      expect(open.overviews[scope].work.forecast).not.toBeNull();
      expect(open.overviews[scope].work).toEqual(done.overviews[scope].work);
      expect(open.overviews[scope].claims).toEqual(done.overviews[scope].claims);
    }
    // The forecast study holds no record of the issue: neither its start nor its finish trains or
    // tests, on the first page or on a later one.
    for (const { study } of [done, open]) {
      expect(study.all).not.toContain(deeper);
      expect(study.project).not.toContain(deeper);
    }
  }
});
