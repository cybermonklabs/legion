import { Database } from "bun:sqlite";
import { pageSize } from "../shared/contract";
import { createHandler, routeRunner } from "./http";
import { accessOptions } from "./index";
import { openReadModel } from "./model";
import { issueTimelineReplayVisibility } from "./model/issue-timeline";
import { createSources } from "./sources";
import type { StoreReader } from "./sources/store";
import type { MembershipRecord, Sources } from "./sources/types";
import { loadSurfaceModules, type SurfaceChild } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import { runJob } from "./surfaces/ask/job";
import type { runQuery } from "./surfaces/ask/query";
import { fixtureCut, overviewFixture, workSnapshot } from "./surfaces/overview/claims-fixture";

/** The caller every request of the hold service names. */
export const caller = "reader@example.com";
const { to } = fixtureCut;

/** The title of the session linked to both OTHER-1 and DEMO-2. */
export const sharedTitle = "Shared run title";

function withOtherProjectAndExperiments(fixture: Sources): Sources {
  const member = (
    issueKey: string,
    host: string,
    sessionId: string,
    title: string | null = null
  ): MembershipRecord => ({
    issueKey,
    host,
    sessionId,
    title,
    role: title === null ? null : "reviewer",
    startedAt: to - 10 * 3_600_000,
    endedAt: null,
    evidence: ["title"],
  });
  return {
    ...fixture,
    async *issues(cut, signal) {
      yield* fixture.issues(cut, signal);
      for (const key of ["OTHER-1", "OTHER-2"])
        yield { key, project: "OTHER", title: `Example ${key}`, status: "todo", ancestors: [] };
    },
    async *memberships(cut, signal) {
      yield* fixture.memberships(cut, signal);
      yield member("OTHER-1", "gamma", "session-three");
      yield member("DEMO-2", "trial", "held-run");
      yield member("OTHER-1", "trial", "free-run");
      // One session linked to both projects: a hold of DEMO withholds its title and transcript
      // in every scope.
      yield member("OTHER-1", "gamma", "shared-run", sharedTitle);
      yield member("DEMO-2", "gamma", "shared-run", sharedTitle);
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
        ["gamma", "shared-run"],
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
        ["gamma", "shared-run"],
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

/**
 * Open work of OTHER: OTHER-1 waits on OTHER-2, which waits on DEMO-6, a prerequisite of another
 * project that the refresh keeps as Dispatch records it. OTHER-1 comes first in the open-work
 * list, so OTHER-2 is also on the page after it.
 */
const otherWork = (
  [
    ["OTHER-1", "OTHER-2"],
    ["OTHER-2", "DEMO-6"],
  ] as const
).map(([key, blocker], index) =>
  workSnapshot(key, 20 + index, to - 5 * 3_600_000, "todo", {
    project: "OTHER",
    ancestors: [],
    blockers: [blocker],
  })
);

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

/**
 * The Timeline's prepared ties of OTHER-1 and of the project OTHER: its three sessions, the one
 * also linked to DEMO-2 among them, so the issue row and the project total of OTHER count them.
 */
function plantOtherTies(db: Database) {
  const insert = db.query(
    `INSERT INTO timeline_ties (kind, target, host, session_id, from_at, to_at)
      VALUES (?, ?, ?, ?, ?, ?)`
  );
  for (const [kind, target] of [
    ["issue", "OTHER-1"],
    ["project", "OTHER"],
  ] as const)
    for (const [host, session] of [
      ["gamma", "session-three"],
      ["gamma", "shared-run"],
      ["trial", "free-run"],
    ] as const)
      insert.run(kind, target, host, session, to - 10 * 3_600_000, to);
}

export type HoldService = {
  db: Database;
  generation: () => string;
  handle: (request: Request) => Promise<Response>;
  spawned: string[];
  /** The SQL of each store read, in order. The store answers no rows. */
  storeReads: string[];
  /** Runs `hook` as each later store read starts, until it is called with `undefined`. */
  duringStoreRead: (hook: (() => void) | undefined) => void;
  /** Runs `hook` as each later Ask child starts, until it is called with `undefined`. */
  duringSpawn: (hook: (() => void) | undefined) => void;
  /**
   * Runs each later Ask question in an Ask child in this process, over the routes' read model,
   * with `query` as its answer step; without one, a child never answers.
   */
  answerAsk: (query: typeof runQuery | undefined) => void;
  close: () => void;
};

/**
 * Every surface served from one Overview fixture model at `dbPath`, as the production entry serves
 * them: no current grant, so recorded holds alone refuse. The model also holds the project OTHER
 * with prepared Timeline ties, an experiment whose session links to DEMO-2 and one whose session
 * links to OTHER-1, a session linked to both projects, and Check-in rows past one page on each
 * project. The store answers no rows and records each read.
 */
export async function holdService(dbPath: string): Promise<HoldService> {
  const surfaces = await loadSurfaceModules();
  const storeReads: string[] = [];
  let storeHook: (() => void) | undefined;
  let spawnHook: (() => void) | undefined;
  const store: StoreReader = (sql: string) => {
    storeReads.push(sql);
    storeHook?.();
    return (async function* () {})();
  };
  const registry = registerSurfaces(surfaces, store);
  const fixture = await overviewFixture(dbPath, {
    migrations: surfaces.flatMap((surface) => surface.migrations ?? []),
    sources: withOtherProjectAndExperiments,
    snapshots: otherWork,
  });
  plantCheckinPages(fixture.db);
  plantOtherTies(fixture.db);
  // The routes run as in a read worker, over their own read model of the file.
  const model = openReadModel(dbPath);
  const spawned: string[] = [];
  let askQuery: typeof runQuery | undefined;
  const childDeps = { model, sources: createSources({}, store), store };
  // No current grant, as the production entry starts the service: holds alone refuse.
  const access = accessOptions(dbPath);
  const main = routeRunner(
    registry.mainRoutes({
      scopeHeld: access.scopeHeld,
      answerWithholds: access.answerWithholds,
      issueTimelineVisibility(projects, saved) {
        using metadata = new Database(dbPath, { readonly: true });
        return metadata.transaction(() =>
          issueTimelineReplayVisibility(metadata, projects, saved)
        )();
      },
      spawnSurface(name, receive): SurfaceChild {
        spawned.push(name);
        spawnHook?.();
        let deliver: (message: unknown) => void = () => undefined;
        let killed = false;
        const exited = Promise.withResolvers<number>();
        if (askQuery)
          void runJob(
            childDeps,
            {
              send: (message) => queueMicrotask(() => killed || receive(message)),
              receive: (next) => {
                deliver = next;
              },
            },
            askQuery
          );
        return {
          started: Promise.resolve(1),
          exited: exited.promise,
          send: (message) => queueMicrotask(() => deliver(message)),
          kill() {
            killed = true;
            exited.resolve(137);
          },
          residentBytes: () => 0,
        };
      },
    })
  );
  const pool = routeRunner(registry.routes({ model, sources: createSources({}, store) }));
  return {
    db: fixture.db,
    generation: fixture.generation,
    handle: createHandler([main, pool], access),
    spawned,
    storeReads,
    duringStoreRead(hook) {
      storeHook = hook;
    },
    duringSpawn(hook) {
      spawnHook = hook;
    },
    answerAsk(query) {
      askQuery = query;
    },
    close() {
      model.close();
      fixture.close();
    },
  };
}

/** Text that comes only from the held project DEMO's rows. */
export const heldText = [
  "DEMO-",
  "Status update: on track",
  "A normal comment",
  "Decisions requested",
  "Planted DEMO-2 comment",
  "Held run title",
];
