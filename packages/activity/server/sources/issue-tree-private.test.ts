import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { createHandler } from "../http";
import { openModel } from "../model";
import { migrations as overviewMigrations, routes as overviewRoutes } from "../surfaces/overview";
import { workRefresh } from "../surfaces/overview/work";
import {
  workCommentChangesSql,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotChangesSql,
  workSnapshotsSql,
} from "../surfaces/overview/work/source";
import { migrations as pullsMigrations } from "../surfaces/pulls";
import { routes as timelineRoutes } from "../surfaces/timeline";
import { migrations as timelineMigrations } from "../surfaces/timeline/storage";
import {
  createIssueTreeSource,
  type IssueTreeIssue,
  type IssueTreeRead,
  type IssueTreeSource,
  publicIssueTreeIssues,
  publicIssueTreeWitnesses,
} from "./issue-tree";
import type { StoreReader } from "./store";
import type { Sources } from "./types";

const directory = temporaryDirectory("activity-issue-tree-private", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
const from = Date.UTC(2025, 1, 1);
const firstCut = { from, to: Date.UTC(2025, 1, 2), observedAt: Date.UTC(2025, 1, 2) + 1_000 };
const movedAt = firstCut.to + 30_000;
const secondCut = { from, to: firstCut.to + 60_000, observedAt: firstCut.observedAt + 60_000 };
const publicProject = "PUBLIC";
const privateProject = "PRIVATE";
const publicRoot = "PUBLIC-1";
const publicChild = "PUBLIC-2";
const privateRoot = "PRIVATE-1";
const privateChild = "PRIVATE-2";
const unknownRoot = "ABSENT-1";
const publicRootTitle = "Public launch checklist";
const publicChildTitle = "Public release notes";
const privateRootTitle = "Secret hiring plan";
const privateChildTitle = "Secret acquisition memo";
const titles: Record<string, string> = {
  [publicRoot]: publicRootTitle,
  [publicChild]: publicChildTitle,
  [privateRoot]: privateRootTitle,
  [privateChild]: privateChildTitle,
};
const privateMarks = [privateProject, privateRootTitle, privateChildTitle];
const answerPaths = [
  "/api/timeline",
  "/api/timeline/summary",
  "/api/overview",
  "/api/overview/checkin",
  "/api/overview/work",
];
const answerScopes: Array<Record<string, string>> = [
  { project: publicProject },
  {},
  { root: publicRoot },
  { root: privateRoot },
  { root: unknownRoot },
];

type Cut = typeof firstCut;

function expectNoPrivate(where: string, text: string) {
  const found = privateMarks.filter((mark) => text.includes(mark));
  expect({ where, found }).toEqual({ where, found: [] });
}

function iso(at: number): string {
  return new Date(at).toISOString();
}

function dispatchRows(project: string, at: number) {
  const moved = at >= movedAt;
  const row = (key: string, parent: string | null, updated = "2025-01-21T00:00:00.000Z") => ({
    key,
    title: titles[key],
    status: "todo",
    parent,
    created_at: "2025-01-20T00:00:00.000Z",
    updated_at: updated,
  });
  if (project === publicProject)
    return [
      row(publicRoot, null),
      moved ? row(publicChild, privateRoot, iso(movedAt)) : row(publicChild, publicRoot),
    ];
  if (project === privateProject) return [row(privateRoot, null), row(privateChild, privateRoot)];
  return [];
}

const publicLives: StoreReader = async function* (sql, params, decode) {
  if (sql === publicIssueTreeWitnesses) {
    for (const project of params.projects as string[])
      if (project === publicProject) yield decode({ project, key: publicRoot });
    return;
  }
  if (sql !== publicIssueTreeIssues) throw new Error("Unexpected census store query.");
  for (const key of params.keys as string[])
    if (key === publicRoot || key === publicChild) yield decode({ project: publicProject, key });
};

async function withDispatch(run: (source: IssueTreeSource, asked: string[]) => Promise<void>) {
  const tokenFile = join(directory, "token");
  writeFileSync(tokenFile, "fixture-token", { mode: 0o600 });
  const asked: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      if (
        request.headers.get("Authorization") !== "Bearer fixture-token" ||
        url.pathname !== "/api/v2/issues"
      )
        return new Response(null, { status: 403 });
      const project = url.searchParams.get("project") ?? "";
      asked.push(project);
      const asOf = url.searchParams.get("as_of") ?? "";
      const since = url.searchParams.get("updated_from");
      const rows = dispatchRows(project, Date.parse(`${asOf.slice(0, 23)}Z`)).filter(
        ({ updated_at }) => since === null || Date.parse(updated_at) >= Date.parse(since)
      );
      const limit = Number(url.searchParams.get("limit"));
      const offset = Number(url.searchParams.get("offset"));
      const items = rows.slice(offset, offset + limit);
      return Response.json(
        {
          items,
          limit,
          offset,
          total: rows.length,
          next: offset + items.length < rows.length ? "/api/v2/issues?page_token=next" : null,
        },
        { headers: { "Dispatch-As-Of": asOf, "Dispatch-As-Of-Absent": "" } }
      );
    },
  });
  try {
    const source = createIssueTreeSource(
      { ACTIVITY_DISPATCH_URL: server.url.href, ACTIVITY_DISPATCH_TOKEN_FILE: tokenFile },
      publicLives
    );
    if (!source) throw new Error("The fixture needs a native source.");
    await run(source, asked);
  } finally {
    await server.stop(true);
  }
}

function workSnapshot(key: string, event: number, ancestors: string[]) {
  return {
    key,
    project: publicProject,
    title: titles[key] ?? null,
    status: "todo",
    ancestors,
    event: String(event),
    at: from,
    observedAt: from,
    type: "issue.created",
    owner: null,
    priority: null,
    resolvedPriority: null,
    claimed: false,
    blockers: [],
    labels: [],
  };
}

const workStore: StoreReader = async function* (sql, _params, decode) {
  if (sql === workCommentsSql || sql === workCommentChangesSql || sql === workSnapshotChangesSql)
    return;
  if (sql === workSnapshotsSql) {
    yield decode(workSnapshot(publicRoot, 1, []));
    yield decode(workSnapshot(publicChild, 2, [publicRoot]));
    return;
  }
  if (sql !== workLivesSql && sql !== workLivesKeyedSql)
    throw new Error("Unexpected Overview source query.");
};

function modelSources(issueTree: IssueTreeSource): Sources {
  return {
    async visibleProjects() {
      return [{ project: publicProject, issueKey: publicRoot }];
    },
    async *issues() {
      yield {
        key: publicRoot,
        project: publicProject,
        title: publicRootTitle,
        status: "todo",
        ancestors: [],
      };
      yield {
        key: publicChild,
        project: publicProject,
        title: publicChildTitle,
        status: "todo",
        ancestors: [publicRoot],
      };
    },
    issueTree,
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      throw new Error("A census refresh must not read a transcript.");
    },
  };
}

function readModelTables(db: Database): Array<[string, string]> {
  const blobs = (_key: string, value: unknown) =>
    value instanceof Uint8Array
      ? Buffer.from(value).toString("latin1")
      : typeof value === "bigint"
        ? String(value)
        : value;
  const tables: Array<[string, string]> = [];
  for (const { name: schema } of db.query<{ name: string }, []>("PRAGMA database_list").all()) {
    const quoted = `"${schema.replaceAll('"', '""')}"`;
    for (const { name } of db
      .query<{ name: string }, []>(`SELECT name FROM ${quoted}.sqlite_master WHERE type = 'table'`)
      .all()) {
      const rows = db.query(`SELECT * FROM ${quoted}."${name.replaceAll('"', '""')}"`).all();
      tables.push([`${schema}.${name}`, JSON.stringify(rows, blobs)]);
    }
  }
  return tables;
}

interface Answer {
  path: string;
  scope: Record<string, string>;
  status: number;
  body: string;
}

async function withModel(
  issueTree: IssueTreeSource,
  run: (fixture: {
    db: Database;
    refresh: (cut: Cut) => Promise<unknown>;
    answers: (cut: Cut) => Promise<Answer[]>;
  }) => Promise<void>
) {
  const sources = modelSources(issueTree);
  const model = openModel(":memory:", [
    ...pullsMigrations,
    ...timelineMigrations,
    ...overviewMigrations,
  ]);
  try {
    const signal = new AbortController().signal;
    const refuse: StoreReader = () => {
      throw new Error("An Activity answer must not query the store.");
    };
    const handle = createHandler([
      ...timelineRoutes({ model, sources, store: refuse }),
      ...overviewRoutes({ model, sources, store: refuse }),
    ]);
    await run({
      db: model.db,
      refresh: (cut) => model.refresh(sources, cut, signal, workRefresh(workStore)),
      async answers(cut) {
        const answers: Answer[] = [];
        for (const path of answerPaths)
          for (const scope of answerScopes) {
            const request = new URL(`http://localhost${path}`);
            for (const [name, value] of Object.entries(scope))
              request.searchParams.set(name, value);
            request.searchParams.set("from", iso(cut.from));
            request.searchParams.set("to", iso(cut.to));
            const response = await handle(
              new Request(request, { headers: { "Tailscale-User-Login": "reader@example.test" } })
            );
            answers.push({
              path,
              scope,
              status: response.status,
              body: await response.text(),
            });
          }
        return answers;
      },
    });
  } finally {
    model.close();
  }
}

function expectNoPrivateAnswers(answers: Answer[]) {
  const unknown = new Map(
    answers.filter(({ scope }) => scope.root === unknownRoot).map((answer) => [answer.path, answer])
  );
  for (const path of ["/api/timeline", "/api/overview", "/api/overview/work"])
    expect(
      answers.find((answer) => answer.path === path && answer.scope.project === publicProject)?.body
    ).toContain(publicRootTitle);
  for (const { path, scope, status, body } of answers) {
    const where = `${path} ${JSON.stringify(scope)}`;
    if (scope.root === privateRoot) {
      const same = unknown.get(path);
      expect({ where, status, body: body.replaceAll(privateRoot, "<root>") }).toEqual({
        where,
        status: same?.status ?? 0,
        body: same?.body.replaceAll(unknownRoot, "<root>") ?? "",
      });
      expectNoPrivate(where, body.replaceAll(privateRoot, "<root>"));
    } else {
      expect({ where, status }).toEqual({ where, status: 200 });
      expectNoPrivate(where, body);
    }
  }
}

function expectNoPrivateReadModel(db: Database, where: string) {
  const tables = readModelTables(db);
  const names = tables.map(([name]) => name);
  expect(names).toContain("main.issue_tree_nodes");
  expect(names).toContain("main.issues");
  expect(tables.find(([name]) => name === "main.issues")?.[1]).toContain(publicRootTitle);
  const found = tables.flatMap(([name, text]) =>
    privateMarks.filter((mark) => text.includes(mark)).map((mark) => `${name}: ${mark}`)
  );
  expect({ where, found }).toEqual({ where, found: [] });
}

test("a census token that reads a private project puts none of its keys or titles in an Activity answer, the read model or the census result", async () => {
  await withDispatch(async (census, asked) => {
    const reads: IssueTreeRead[] = [];
    await withModel(
      async (...args) => {
        const read = await census(...args);
        reads.push(read);
        return read;
      },
      async ({ db, refresh, answers }) => {
        for (const cut of [firstCut, secondCut]) {
          await refresh(cut);
          expectNoPrivateReadModel(db, `read model after the cut at ${iso(cut.to)}`);
          expectNoPrivateAnswers(await answers(cut));
          expectNoPrivateReadModel(db, `read model after the answers at ${iso(cut.to)}`);
        }
        expect(reads).toHaveLength(2);
        expectNoPrivate("census results", JSON.stringify(reads));
        expect(reads[1]?.issues.find(({ key }) => key === publicChild)).toMatchObject({
          parent: null,
          withheld: ["payload.parent"],
        });
        expect(
          db
            .query("SELECT parent, parent_known FROM issue_tree_nodes WHERE issue_key = ?")
            .get(publicChild)
        ).toEqual({ parent: null, parent_known: 0 });
      }
    );
    expect(asked.length).toBeGreaterThan(0);
    expect([...new Set(asked)]).toEqual([publicProject]);
  });
});

test("the census source keeps a private project's keys and titles out of its result when it is asked to list that project", async () => {
  await withDispatch(async (census, asked) => {
    const result = await census(
      {
        to: secondCut.to,
        observedAt: secondCut.observedAt,
        visibleProjects: [privateProject, publicProject],
      },
      null,
      new AbortController().signal
    );
    expect([...new Set(asked)].sort()).toEqual([privateProject, publicProject]);
    expectNoPrivate("census result", JSON.stringify(result));
    expect(result.state).not.toBe("complete");
    expect(result.checkpoint).toBeNull();
    expect(result.issues.map(({ key }) => key)).toEqual([publicRoot, publicChild]);
    expect(result.issues.find(({ key }) => key === publicChild)?.parent).toBeNull();
  });
});

function treeIssue(key: string, parent: string | null): IssueTreeIssue {
  return {
    key,
    project: key.slice(0, key.lastIndexOf("-")),
    title: titles[key] ?? null,
    status: "todo",
    parent,
  };
}

test.each(["a full read", "a read of changes with fresh keys"] as const)(
  "the writer keeps a private project's keys and titles out of the read model and the answers when the census gives them in %s",
  async (shape) => {
    const everyKey = [publicRoot, publicChild, privateRoot, privateChild];
    const previousCheckpoints: unknown[] = [];
    const leaked: IssueTreeSource = async (cut, previous) => {
      previousCheckpoints.push(previous);
      const checkpoint = {
        to: cut.to,
        observedAt: cut.observedAt,
        cursor: cut.to,
        visibilityEpoch: null,
        projects: [...(cut.visibleProjects ?? [])],
      };
      const privateIssues = [treeIssue(privateRoot, null), treeIssue(privateChild, privateRoot)];
      if (shape === "a full read")
        return {
          state: "complete",
          checkpoint,
          base: null,
          issues: [
            treeIssue(publicRoot, null),
            treeIssue(publicChild, privateRoot),
            ...privateIssues,
          ],
          removed: [],
        };
      if (previous === null)
        return {
          state: "complete",
          checkpoint,
          base: null,
          issues: [treeIssue(publicRoot, null), treeIssue(publicChild, publicRoot)],
          removed: [],
        };
      return {
        state: "complete",
        checkpoint,
        base: previous.cursor,
        issues: [treeIssue(publicChild, privateRoot), ...privateIssues],
        removed: [],
        freshAuthorizedKeys: everyKey,
      };
    };
    await withModel(leaked, async ({ db, refresh, answers }) => {
      const cuts = shape === "a full read" ? [firstCut] : [firstCut, secondCut];
      for (const cut of cuts) {
        await refresh(cut);
        expectNoPrivateReadModel(db, `read model after the cut at ${iso(cut.to)}`);
        expectNoPrivateAnswers(await answers(cut));
        expectNoPrivateReadModel(db, `read model after the answers at ${iso(cut.to)}`);
      }
      expect(
        db
          .query("SELECT parent, parent_known FROM issue_tree_nodes WHERE issue_key = ?")
          .get(publicChild)
      ).toEqual({ parent: null, parent_known: 0 });
      if (shape === "a read of changes with fresh keys")
        expect(previousCheckpoints[1]).toMatchObject({ to: firstCut.to, visibilityEpoch: null });
    });
  }
);
