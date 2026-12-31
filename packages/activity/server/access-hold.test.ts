import { Database } from "bun:sqlite";
import { afterAll, beforeAll, expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { accessMessage, pageSize, type Scope } from "../shared/contract";
import { accessUnavailable } from "./access";
import { createHandler, defineRoute, routeRunner } from "./http";
import { accessOptions } from "./index";
import { openReadModel } from "./model";
import {
  holdIssueTimelineVisibility,
  issueTimelineReplayVisibility,
  restoreIssueTimelineVisibility,
} from "./model/issue-timeline";
import { createSources } from "./sources";
import type { StoreReader } from "./sources/store";
import type { MembershipRecord, Sources } from "./sources/types";
import { loadSurfaceModules, type SurfaceChild } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import {
  fixtureCut,
  fixtureQuery,
  fixtureSince,
  overviewFixture,
} from "./surfaces/overview/claims-fixture";
import { workGroups } from "./surfaces/overview/work/contract";

const memory = memoryRoot({ need: 64 * 1024 * 1024 });
// The shared model lives for the whole file; `temp()` directories end with their test.
const modelDirectory = temporaryDirectory("activity-access-hold-model", { root: memory });
const temp = temporaryDirectories("activity-access-hold", { root: memory });
const caller = "reader@example.com";
const { to } = fixtureCut;

function withOtherProjectAndExperiments(fixture: Sources): Sources {
  const member = (issueKey: string, host: string, sessionId: string): MembershipRecord => ({
    issueKey,
    host,
    sessionId,
    title: null,
    role: null,
    startedAt: to - 10 * 3_600_000,
    endedAt: null,
    evidence: ["title"],
  });
  return {
    ...fixture,
    async *issues(cut, signal) {
      yield* fixture.issues(cut, signal);
      yield {
        key: "OTHER-1",
        project: "OTHER",
        title: "Example OTHER-1",
        status: "todo",
        ancestors: [],
      };
    },
    async *memberships(cut, signal) {
      yield* fixture.memberships(cut, signal);
      yield member("OTHER-1", "gamma", "session-three");
      yield member("DEMO-2", "trial", "held-run");
      yield member("OTHER-1", "trial", "free-run");
    },
    experimentHosts: { modern: "trial", legacy: null },
    async *experiments() {
      for (const [experimentId, sessionId, title] of [
        ["exp-held", "held-run", "Held run title"],
        ["exp-free", "free-run", "Free run title"],
      ] as const)
        yield {
          experimentId,
          host: "trial",
          sessionId,
          title,
          role: "worker",
          startedAt: to - 10 * 3_600_000,
          endedAt: null,
          evidence: "experiment_path",
        };
    },
    async *activity(cut, signal) {
      yield* fixture.activity(cut, signal);
      for (const [host, sessionId] of [
        ["gamma", "session-three"],
        ["trial", "held-run"],
        ["trial", "free-run"],
      ] as const)
        yield { host, sessionId, at: to - 3 * 3_600_000, count: 2 };
    },
    async *transcriptSpans() {
      for (const [host, sessionId] of [
        ["alpha", "session-one"],
        ["beta", "session-two"],
        ["gamma", "session-three"],
        ["trial", "held-run"],
        ["trial", "free-run"],
      ] as const)
        yield { host, sessionId, from: to - 10 * 3_600_000, to };
    },
    async coverage(cut, signal, links) {
      return [
        ...(await fixture.coverage(cut, signal, links)),
        ...["gamma", "trial"].map((host) => ({
          source: "transcripts",
          host,
          through: to,
          completeThrough: to,
          state: "complete" as const,
          detail: null,
        })),
      ];
    },
  };
}

/** Check-in rows past one page on each project, so the continuation route has a cursor. */
function plantCheckinPages(db: Database) {
  const comment = db
    .query<Record<string, string | number | null>, []>(
      "SELECT * FROM checkin_dispatch WHERE text = 'A normal comment'"
    )
    .get();
  if (!comment) throw new Error("The fixture has no comment to copy.");
  const columns = Object.keys(comment);
  const insert = db.query(
    `INSERT INTO checkin_dispatch (${columns.join(", ")}) VALUES (${columns.map(() => "?").join(", ")})`
  );
  for (const [offset, issueKey] of [
    [10_000, "DEMO-2"],
    [20_000, "OTHER-1"],
  ] as const)
    for (let index = 0; index <= pageSize; index++)
      insert.run(
        ...Object.values({
          ...comment,
          seq: offset + index,
          issue_key: issueKey,
          at: Number(comment.at) + index,
          object_id: `planted-${offset + index}`,
          text: `Planted ${issueKey} comment ${index}`,
        })
      );
}

type Service = {
  db: Database;
  generation: () => string;
  handle: (request: Request) => Promise<Response>;
  spawned: string[];
  close: () => void;
};
let service: Service;

beforeAll(async () => {
  const dbPath = join(modelDirectory, "model.sqlite");
  const surfaces = await loadSurfaceModules();
  const store: StoreReader = async function* () {};
  const registry = registerSurfaces(surfaces, store);
  const fixture = await overviewFixture(dbPath, {
    migrations: surfaces.flatMap((surface) => surface.migrations ?? []),
    sources: withOtherProjectAndExperiments,
  });
  plantCheckinPages(fixture.db);
  // The routes run as in a read worker, over their own read model of the file.
  const model = openReadModel(dbPath);
  const spawned: string[] = [];
  const main = routeRunner(
    registry.mainRoutes({
      issueTimelineVisibility(projects, saved) {
        using metadata = new Database(dbPath, { readonly: true });
        return metadata.transaction(() =>
          issueTimelineReplayVisibility(metadata, projects, saved)
        )();
      },
      spawnSurface(name): SurfaceChild {
        spawned.push(name);
        return {
          started: Promise.resolve(1),
          exited: new Promise<number>(() => undefined),
          send() {},
          kill() {},
          residentBytes: () => 0,
        };
      },
    })
  );
  const pool = routeRunner(registry.routes({ model, sources: createSources({}, store) }));
  service = {
    db: fixture.db,
    generation: fixture.generation,
    // No current grant, as the production entry starts the service: holds alone refuse.
    handle: createHandler([main, pool], accessOptions(dbPath)),
    spawned,
    close() {
      model.close();
      fixture.close();
    },
  };
});
afterAll(() => service.close());

async function call(path: string, query: Record<string, string>, body?: object) {
  const response = await service.handle(
    new Request(`http://localhost${path}?${new URLSearchParams(query)}`, {
      method: body ? "POST" : "GET",
      headers: { "Tailscale-User-Login": caller, "Content-Type": "application/json" },
      ...(body && { body: JSON.stringify(body) }),
    })
  );
  return { status: response.status, text: await response.text() };
}

const window = { from: fixtureQuery.from, to: fixtureQuery.to };
const windowMs = { from: Date.parse(window.from), to: Date.parse(window.to) };
type Target = {
  query: Record<string, string>;
  scope: Scope;
  issue: string;
  host: string;
  session: string;
  experiment?: string;
};
const demo = { issue: "DEMO-2", host: "alpha", session: "session-one" };
/** Scopes that include the held project DEMO. */
const held: Record<string, Target> = {
  root: { query: { root: "DEMO-1" }, scope: { kind: "roots", roots: ["DEMO-1"] }, ...demo },
  project: { query: { project: "DEMO" }, scope: { kind: "project", project: "DEMO" }, ...demo },
  all: { query: { scope: "all" }, scope: { kind: "all" }, ...demo },
  default: { query: {}, scope: { kind: "all" }, ...demo },
};
const heldExperiment: Target = {
  query: { experiment: "exp-held" },
  scope: { kind: "experiments", ids: ["exp-held"] },
  issue: "",
  experiment: "exp-held",
  host: "trial",
  session: "held-run",
};
/** Scopes without DEMO: another project, and an experiment whose session links to that project. */
const other: Target = {
  query: { project: "OTHER" },
  scope: { kind: "project", project: "OTHER" },
  issue: "OTHER-1",
  host: "gamma",
  session: "session-three",
};
const freeExperiment: Target = {
  query: { experiment: "exp-free" },
  scope: { kind: "experiments", ids: ["exp-free"] },
  issue: "",
  experiment: "exp-free",
  host: "trial",
  session: "free-run",
};
const heldText = [
  "DEMO-",
  "Status update: on track",
  "A normal comment",
  "Decisions requested",
  "Planted DEMO-2 comment",
  "Held run title",
];

function cursor(fields: unknown[]) {
  return Buffer.from(JSON.stringify(fields)).toString("base64url");
}
const rowOf = (target: Target): Record<string, string> =>
  target.experiment ? { experimentId: target.experiment } : { issue: target.issue };
const sessionOf = (target: Target) => ({
  ...rowOf(target),
  host: target.host,
  session: target.session,
});

type Kind = "held" | "heldExperiment" | "other" | "freeExperiment";
type RouteCase = {
  path: string;
  /** The route's own parameters for a target, read once before the hold. */
  query: (target: Target) => Promise<Record<string, string>> | Record<string, string>;
  experiments?: true;
  /**
   * What the route answers by itself, by kind of target; 200 unless the fixture lacks the route's
   * data (a cursor position, a store read, a pull request of the other project).
   */
  answers?: Partial<Record<Kind, number>>;
};

async function json(path: string, query: Record<string, string>) {
  return JSON.parse((await call(path, { ...window, ...query })).text);
}

async function checkinCursor(target: Target) {
  const next = (await json("/api/overview/checkin", { ...target.query, since: fixtureSince }))
    .changes?.next;
  return typeof next === "string" ? next : "none";
}

/** A cursor after the first open-work row: a position the list holds. */
async function workCursor(target: Target) {
  const first = (await json("/api/overview/work", target.query)).issues?.rows?.[0];
  return cursor([
    service.generation(),
    "open-work",
    target.scope,
    windowMs.from,
    windowMs.to,
    fixtureCut.observedAt,
    Math.max(0, workGroups.indexOf(first?.group)),
    first?.key ?? "A-1",
  ]);
}

async function firstRole(target: Target) {
  const roles = await json("/api/timeline/roles", {
    ...target.query,
    ...rowOf(target),
    generation: service.generation(),
  });
  return String(roles.roles?.rows?.[0]?.role ?? "none");
}

const cases: RouteCase[] = [
  { path: "/api/overview", query: () => ({}), experiments: true },
  { path: "/api/overview/checkin", query: () => ({ since: fixtureSince }), experiments: true },
  {
    path: "/api/overview/checkin/page",
    query: async (target) => ({
      section: "changes",
      cursor: await checkinCursor(target),
      since: fixtureSince,
    }),
    experiments: true,
    // An experiment scope has no Check-in changes, so no cursor.
    answers: { heldExperiment: 400, freeExperiment: 400 },
  },
  { path: "/api/overview/work", query: () => ({}), experiments: true },
  {
    path: "/api/overview/work/page",
    query: async (target) => ({ cursor: await workCursor(target) }),
    experiments: true,
    // The OTHER project has no open-work row, so its cursor names no position.
    answers: { other: 400 },
  },
  {
    path: "/api/overview/work/should-move/page",
    query: (target) => ({
      cursor: cursor([
        service.generation(),
        "should-move",
        target.scope,
        windowMs.from,
        windowMs.to,
        fixtureCut.observedAt,
        windowMs.from,
        0,
        0,
        "A-1",
      ]),
    }),
    experiments: true,
    // The fixture's issue scopes have no should-move row, so this cursor names no position.
    answers: { held: 400, other: 400 },
  },
  { path: "/api/pulls", query: () => ({}) },
  {
    path: "/api/pulls/detail",
    query: () => ({ repo: "example/overview", number: "11", generation: service.generation() }),
    // The pull request is credited to DEMO-3 only.
    answers: { other: 404 },
  },
  { path: "/api/timeline", query: () => ({}), experiments: true },
  { path: "/api/timeline/summary", query: () => ({}), experiments: true },
  {
    path: "/api/timeline/roles",
    query: (target) => ({ ...rowOf(target), generation: service.generation() }),
    experiments: true,
  },
  {
    path: "/api/timeline/sessions",
    query: async (target) => ({
      ...rowOf(target),
      role: await firstRole(target),
      generation: service.generation(),
    }),
    experiments: true,
  },
  {
    path: "/api/timeline/markers",
    query: (target) => ({ issue: target.issue, generation: service.generation() }),
  },
  {
    path: "/api/timeline/transcript",
    query: (target) => ({ ...sessionOf(target), generation: service.generation() }),
    experiments: true,
  },
  ...["/api/timeline/skills", "/api/timeline/skill-subagents"].map(
    (path): RouteCase => ({
      path,
      query: (target) => ({ ...sessionOf(target), generation: service.generation() }),
      experiments: true,
      // The fixture's store answers no Skills evidence read, so the route fails by itself.
      answers: { held: 500, heldExperiment: 500, other: 500, freeExperiment: 500 },
    })
  ),
  {
    path: "/api/timeline/workflow-skill-sessions",
    query: (target) => ({ issue: target.issue, generation: service.generation() }),
  },
  {
    path: "/api/ask/transcript",
    query: (target) => ({ host: target.host, session: target.session }),
    experiments: true,
  },
  { path: "/api/experiment", query: () => ({}), experiments: true },
];

const refusal = { error: { code: "access_denied", message: accessMessage } };
const shown = (text: string) => heldText.filter((part) => text.includes(part));

for (const route of cases)
  test(`a recorded hold refuses ${route.path} for each scope that includes the held project and serves the others`, async () => {
    const issueScopes = route.path !== "/api/experiment";
    const targets: (readonly [string, Kind, Target])[] = [
      ...(issueScopes
        ? Object.entries(held).map(([name, target]): [string, Kind, Target] => [
            name,
            "held",
            target,
          ])
        : []),
      ...(route.experiments
        ? [["held experiment", "heldExperiment", heldExperiment] as const]
        : []),
      ...(issueScopes ? [["other project", "other", other] as const] : []),
      ...(route.experiments
        ? [["other experiment", "freeExperiment", freeExperiment] as const]
        : []),
    ];
    const requests = await Promise.all(
      targets.map(async ([name, kind, target]) => ({
        name,
        kind,
        query: { ...window, ...target.query, ...(await route.query(target)) },
      }))
    );
    // Each request is read once before the hold, which fills any cache the route keeps.
    for (const { name, kind, query } of requests) {
      const { status, text } = await call(route.path, query);
      expect({ name, status }).toEqual({ name, status: route.answers?.[kind] ?? 200 });
      if (name === "root" && status === 200) expect(shown(text)).toContain("DEMO-");
    }
    holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    try {
      for (const { name, kind, query } of requests) {
        const { status, text } = await call(route.path, query);
        if (kind === "held" || kind === "heldExperiment")
          expect({ name, status, body: JSON.parse(text) }).toEqual({
            name,
            status: 403,
            body: refusal,
          });
        else {
          expect({ name, status }).toEqual({ name, status: route.answers?.[kind] ?? 200 });
          expect({ name, shown: shown(text) }).toEqual({ name, shown: [] });
        }
      }
    } finally {
      restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    }
  });

test("Check-in under a hold leaves out DEMO-2's saved Dispatch comment text", async () => {
  const query = { ...window, root: "DEMO-1", since: fixtureSince };
  const before = await call("/api/overview/checkin", query);
  expect(shown(before.text)).toEqual(expect.arrayContaining(heldText.slice(1, 4)));
  holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
  try {
    const after = await call("/api/overview/checkin", query);
    expect({ status: after.status, shown: shown(after.text) }).toEqual({ status: 403, shown: [] });
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
  }
});

test("a fresh Ask in a scope that includes a held project is refused before any job starts", async () => {
  const body = { question: "How many issues are in scope?" };
  holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
  try {
    for (const [name, target] of Object.entries({ ...held, heldExperiment })) {
      const { status, text } = await call("/api/ask", target.query, body);
      expect({ name, status, body: JSON.parse(text) }).toEqual({
        name,
        status: 403,
        body: refusal,
      });
    }
    expect(service.spawned).toEqual([]);
    for (const [name, target] of Object.entries({ other, freeExperiment })) {
      const { status, text } = await call("/api/ask", target.query, body);
      expect({ name, status, state: JSON.parse(text).status }).toEqual({
        name,
        status: 200,
        state: "planning",
      });
    }
    expect(service.spawned).toEqual(["ask", "ask"]);
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
  }
});

test("a hold recorded while a route reads refuses the answer it read", async () => {
  const dbPath = service.db.filename;
  const handle = createHandler(
    [
      defineRoute({
        path: "/api/probe",
        schema: z.strictObject({ issue: z.string() }),
        handle() {
          holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
          return { issue: "DEMO-2" };
        },
      }),
    ],
    accessOptions(dbPath)
  );
  try {
    const response = await handle(
      new Request("http://localhost/api/probe?project=DEMO", {
        headers: { "Tailscale-User-Login": caller },
      })
    );
    expect({ status: response.status, body: await response.json() }).toEqual({
      status: 403,
      body: refusal,
    });
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
  }
});

test("a route that serves project rows answers 503 when the holds cannot be read", async () => {
  const handle = createHandler(
    [defineRoute({ path: "/api/probe", schema: z.null(), handle: () => null })],
    accessOptions(join(temp(), "missing", "model.sqlite"))
  );
  const response = await handle(
    new Request("http://localhost/api/probe?project=OTHER", {
      headers: { "Tailscale-User-Login": caller },
    })
  );
  const unavailable = accessUnavailable();
  expect({ status: response.status, body: await response.json() }).toEqual({
    status: unavailable.status,
    body: { error: { code: unavailable.code, message: unavailable.message } },
  });
});
