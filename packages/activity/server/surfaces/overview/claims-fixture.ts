import type { Database, SQLQueryBindings } from "bun:sqlite";
import { createHandler } from "../../http";
import { openModel, type RefreshStep } from "../../model";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { migrations as pullsMigrations } from "../pulls";
import { preparePulls } from "../pulls/schema";
import { migrations as timelineMigrations } from "../timeline/storage";
import { stampTargets } from "../timeline/target-work";
import { checkinHistorySql, checkinWindowSql, windowKinds } from "./checkin/storage";
import { deploysSurface } from "./deploys";
import { migrations, refresh, routes } from "./index";
import {
  workCommentChangesSql,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotChangesSql,
  workSnapshotsSql,
} from "./work/source";

const minute = 60_000;
const hour = 60 * minute;
const day = 24 * hour;
const iso = (at: number) => new Date(at).toISOString();

/** The fixture's cut: a week of data that ends at `to`, received through `observedAt`. */
export const fixtureCut = {
  from: Date.parse("2026-12-16T21:00:00.000Z"),
  to: Date.parse("2026-12-23T21:00:00.000Z"),
  observedAt: Date.parse("2026-12-23T21:05:00.000Z"),
};
const { from, to, observedAt } = fixtureCut;
/** The selection every fixture read uses unless a test names another. */
export const fixtureQuery = { root: "DEMO-1", from: iso(to - day), to: iso(to) };
/** The explicit checkpoint of the fixture's check-in reads. */
export const fixtureSince = iso(to - 12 * hour);
const repo = "example/overview";
const reader = "reader@example.com";
const created = from + hour;

const issueKeys = ["DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4", "DEMO-5", "DEMO-6"];

const sources: Sources = {
  async *issues() {
    for (const key of issueKeys)
      yield {
        key,
        project: "DEMO",
        title: `Example ${key}`,
        status: key === "DEMO-3" ? "done" : "todo",
        ancestors: key === "DEMO-1" ? [] : ["DEMO-1"],
      };
  },
  async issueTree(cut) {
    return {
      state: "complete",
      checkpoint: { ...cut, cursor: cut.to, visibilityEpoch: "fixture-public-project" },
      base: null,
      issues: issueKeys.map((key) => ({
        key,
        project: "DEMO",
        title: `Example ${key}`,
        status: key === "DEMO-3" ? "done" : "todo",
        parent: key === "DEMO-1" ? null : "DEMO-1",
      })),
      removed: [],
    };
  },
  async *memberships() {
    for (const [host, sessionId, issueKey] of [
      ["alpha", "session-one", "DEMO-2"],
      ["beta", "session-two", "DEMO-3"],
    ] as const)
      yield {
        issueKey,
        host,
        sessionId,
        title: null,
        role: null,
        startedAt: to - 10 * hour,
        endedAt: null,
        evidence: ["title"],
      };
  },
  async *activity() {
    for (const [host, sessionId, at] of [
      ["alpha", "session-one", to - 10 * hour],
      ["alpha", "session-one", to - hour],
      ["beta", "session-two", to - 9 * hour],
      ["beta", "session-two", to - 2 * hour],
    ] as const)
      yield { host, sessionId, at, count: 3 };
  },
  async *intervals() {},
  async *markers() {},
  async coverage() {
    // The fixture supplies a proved cohort and the transcript frontier of each host.
    return [
      ...["issue links", "memberships", "experiment membership"].map((source) => ({
        source,
        host: null,
        through: to,
        completeThrough: to,
        state: "complete" as const,
        detail: null,
      })),
      ...["alpha", "beta"].map((host) => ({
        source: "transcripts",
        host,
        through: to,
        completeThrough: to,
        state: "complete" as const,
        detail: null,
      })),
    ];
  },
  async transcript() {
    return [];
  },
};

const snapshot = (
  key: string,
  event: number,
  at: number,
  status: string,
  options: {
    type?: string;
    blockers?: string[];
    priority?: number | null;
    resolvedPriority?: number | null;
    claimed?: boolean;
  } = {}
) => ({
  key,
  event: String(event),
  at,
  observedAt: at + 500,
  project: "DEMO",
  type: options.type ?? "issue.created",
  title: `Example ${key}`,
  status,
  owner: reader,
  priority: options.priority ?? null,
  resolvedPriority: options.resolvedPriority ?? null,
  claimed: options.claimed ?? false,
  ancestors: key === "DEMO-1" ? [] : ["DEMO-1"],
  blockers: options.blockers ?? [],
  labels: ["type:task"],
});
const snapshots = [
  snapshot("DEMO-1", 1, created, "todo", { priority: 2, resolvedPriority: 2 }),
  snapshot("DEMO-2", 2, created, "in_progress", { blockers: ["DEMO-6"], resolvedPriority: 2 }),
  snapshot("DEMO-3", 3, created, "todo", { priority: 3, resolvedPriority: 3 }),
  snapshot("DEMO-3", 4, to - 2 * hour, "done", {
    type: "issue.updated",
    priority: 3,
    resolvedPriority: 3,
  }),
  snapshot("DEMO-6", 5, created, "todo", { priority: 2, resolvedPriority: 2 }),
];

const record = (
  id: number,
  kind: string,
  issueKey: string,
  at: number,
  fields: {
    text?: string;
    state?: string;
    repo?: string;
    number?: number;
    credit?: string;
    actor?: string;
  } = {},
  received = at + 500
) => ({
  id: String(id),
  kind,
  issueKey,
  at,
  observedAt: received,
  actor: fields.actor ?? "session-1",
  actorKind: fields.actor ? "user" : "session",
  object: kind.startsWith("comment.") ? `comment-${id}` : "",
  text: fields.text ?? "",
  version: 0,
  state: fields.state ?? "",
  repo: fields.repo ?? "",
  number: fields.number ?? 0,
  credit: fields.credit ?? "",
  commit: "",
  nativeAt: "",
  askId: "",
});
const records = [
  ...["DEMO-1", "DEMO-2", "DEMO-3", "DEMO-6"].map((key, i) =>
    record(i + 1, "issue.created", key, created, { state: "todo" })
  ),
  {
    ...record(5, "issue.updated", "DEMO-3", to - 2 * hour, { state: "done" }),
    changed: '["status"]',
  },
  record(6, "issue.created", "DEMO-5", to + minute, { state: "todo" }, to + 2 * minute),
  record(7, "issue.pull_request_attribution_changed", "DEMO-3", to - 3 * hour, {
    repo,
    number: 11,
    credit: "DEMO-3",
  }),
  record(8, "comment.created", "DEMO-2", to - 20 * hour, { text: "Status update: on track" }),
  record(9, "comment.created", "DEMO-2", to - 3 * hour, { text: "A normal comment" }),
  record(10, "comment.created", "DEMO-2", to - 2.5 * hour, {
    text: "Decisions requested:\n1. Keep the pool at four?",
  }),
  record(11, "comment.created", "DEMO-2", to - 16 * hour, {
    text: "The reader's own last comment",
    actor: reader,
  }),
];

function overviewStore(
  failing: () => boolean,
  workSnapshots: typeof snapshots = snapshots
): StoreReader {
  return async function* (sql, params, decode) {
    if (failing()) throw new Error("The fixture store refused the read.");
    const number = (name: string) => Number(params[name]);
    if (sql === workSnapshotsSql || sql === workSnapshotChangesSql) {
      const changes = sql === workSnapshotChangesSql;
      for (const row of workSnapshots)
        if (
          row.at <= number("to") &&
          row.observedAt <= number("observedAt") &&
          (!changes || row.observedAt >= number("lower") || row.at > number("previousTo"))
        )
          yield decode(row);
      return;
    }
    if (
      sql === workCommentsSql ||
      sql === workCommentChangesSql ||
      sql === workLivesSql ||
      sql === workLivesKeyedSql
    )
      return;
    if (sql !== checkinHistorySql && sql !== checkinWindowSql)
      throw new Error("The fixture store does not know this query.");
    const windowed = sql === checkinWindowSql;
    for (const row of records) {
      if ((windowKinds as readonly string[]).includes(row.kind) !== windowed) continue;
      if (row.observedAt < number("lower") || row.observedAt >= number("observedAt")) continue;
      if (windowed && (row.at < number("sliceFrom") || row.at >= number("sliceTo"))) continue;
      yield decode(row);
    }
  };
}

function pullsStep(failing: () => boolean): RefreshStep {
  return {
    surface: "pulls",
    async prepare(cut) {
      if (failing()) throw new Error("The fixture pull request read failed.");
      return (db, generation) => {
        db.run("DELETE FROM pulls_credit; DELETE FROM pulls_snapshot;");
        const credit = db.query(`INSERT INTO pulls_credit
          (repo, number, issue_key, project, terminal, terminal_at) VALUES (?, ?, ?, 'DEMO', ?, ?)`);
        credit.run(repo, 11, "DEMO-3", "merged", to - hour);
        credit.run(repo, 12, "DEMO-2", null, null);
        const pull = db.query(`INSERT INTO pulls_snapshot
          (repo, number, id, title, search, state, updated, received, head_sha)
          VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL)`);
        for (const [number, state, updated] of [
          [11, "open", to - 5 * hour],
          [11, "merged", to - hour],
          [12, "open", to - 4 * hour],
        ] as const)
          pull.run(
            repo,
            number,
            `fact-${number}-${updated}`,
            `Change ${number}`,
            `${repo}#${number} change ${number}`,
            state,
            updated,
            updated + 5_000
          );
        const observed = cut.observedAt ?? cut.to;
        preparePulls(db, { generation, captured: observed, observedAt: observed }, "all");
        return undefined;
      };
    },
  };
}

/**
 * The production state of the fixture's one merge: both programs of the repository run it. The
 * real step reads git and GitHub, which a claims fixture has neither of.
 */
function deploysStep(): RefreshStep {
  return {
    surface: deploysSurface,
    async prepare(cut) {
      return (db, generation) => {
        db.run(
          "DELETE FROM overview_deploy_repo; DELETE FROM overview_deploy_program; DELETE FROM overview_deploy_merge; DELETE FROM overview_deploy_publication;"
        );
        db.run("INSERT INTO overview_deploy_repo VALUES (?,?,?,?,NULL)", [
          repo,
          2,
          to - 30 * minute,
          0,
        ]);
        const program = db.query("INSERT INTO overview_deploy_program VALUES (?,?,?,?,NULL)");
        for (const [name, at] of [
          ["blue", to - 30 * minute],
          ["green", to - hour],
        ] as const)
          program.run(repo, name, "a".repeat(40), at);
        db.run("INSERT INTO overview_deploy_merge VALUES (?,?,?,?,?,?,NULL)", [
          repo,
          11,
          "b".repeat(40),
          to - hour,
          2,
          2,
        ]);
        db.run("INSERT INTO overview_deploy_publication VALUES (?,?,?)", [
          generation,
          cut.observedAt ?? cut.to,
          cut.from,
        ]);
        return undefined;
      };
    },
  };
}

type Row = Record<string, SQLQueryBindings>;

function changing(
  db: Database,
  table: string,
  where: string,
  change: string,
  ...values: SQLQueryBindings[]
) {
  const saved = db.query<Row, []>(`SELECT * FROM ${table} WHERE ${where}`).all();
  db.query(change).run(...values);
  return () => {
    db.run(`DELETE FROM ${table} WHERE ${where}`);
    for (const row of saved) {
      const columns = Object.keys(row);
      db.query(
        `INSERT INTO ${table} (${columns.join(", ")}) VALUES (${columns.map(() => "?").join(", ")})`
      ).run(...Object.values(row));
    }
  };
}

/**
 * A read model with nonzero values in every Overview figure, published through the real
 * refresh: six issues under DEMO-1 (one with no snapshot, one created after the cut), two
 * linked sessions on two hosts, one merged and one open pull request, and check-in records.
 * Each `flip` changes one source's state in place, keeps the data rows, and returns its undo.
 * `unlinked` issues come from Dispatch with no snapshot, so their parents, and their link to
 * DEMO-1, are unknown, while their own records stay. `urgent` issues carry critical priority, so
 * an unclaimed one that waits on nothing is on the should-move card. `parents` replaces the
 * ancestor chain, nearest first, that the snapshot of each issue it names gives. `late` issues
 * are created 6 hours before the cut, so the completion series has points before them. Without
 * `authorizedTree`, the refresh reads no authorized issue tree, so only the issue snapshots place
 * the issues.
 */
export async function overviewFixture(
  path = ":memory:",
  {
    experimentSource = false,
    unlinked = [],
    urgent = [],
    authorizedTree = true,
    parents = {},
    late = [],
  }: {
    experimentSource?: boolean;
    unlinked?: readonly string[];
    urgent?: readonly string[];
    authorizedTree?: boolean;
    parents?: Readonly<Partial<Record<string, readonly string[]>>>;
    late?: readonly string[];
  } = {}
) {
  const model = openModel(path, [...pullsMigrations, ...timelineMigrations, ...migrations]);
  const failing = { overview: false, pulls: false };
  const store = overviewStore(
    () => failing.overview,
    snapshots.map((row) => {
      const ranked = urgent.includes(row.key) ? { ...row, priority: 0, resolvedPriority: 0 } : row;
      if (!late.includes(row.key) || row.type !== "issue.created") return ranked;
      return { ...ranked, at: to - 6 * hour, observedAt: to - 6 * hour + 500 };
    })
  );
  const steps = [...refresh(store), pullsStep(() => failing.pulls), deploysStep()];
  const { issueTree, ...snapshotSources } = sources;
  // The fixture's Dispatch states each issue's parent once: the access check gives the same
  // parent, the nearest ancestor, as the snapshot whose chain `parents` replaces.
  const checkedTree: NonNullable<Sources["issueTree"]> = async (...args) => {
    if (issueTree === undefined) throw new Error("The fixture has no access check.");
    const read = await issueTree(...args);
    return {
      ...read,
      issues: read.issues.map((issue) => {
        const chain = parents[issue.key];
        return chain ? { ...issue, parent: chain[0] ?? null } : issue;
      }),
    };
  };
  const issueSources: Sources = {
    ...snapshotSources,
    ...(authorizedTree && { issueTree: checkedTree }),
    async *issues(cut, signal) {
      for await (const row of sources.issues(cut, signal)) {
        const chain = parents[row.key];
        yield unlinked.includes(row.key)
          ? { ...row, title: null, status: null, ancestors: null }
          : { ...row, ancestors: chain ? [...chain] : row.ancestors };
      }
    },
  };
  const fixtureSources: Sources = experimentSource
    ? {
        ...issueSources,
        async *experiments() {},
        async coverage(cut, signal, links) {
          const rows = await sources.coverage(cut, signal, links);
          return rows.filter(({ source }) => source !== "experiment membership");
        },
      }
    : issueSources;
  const generation = () =>
    model.db.query<{ id: string }, []>("SELECT id FROM generation").get()?.id ?? "";
  // The Timeline prepares the agent time of each issue tree, and stamps it with the generation
  // it belongs to, so the issue rows read the hours of DEMO-1 and DEMO-3 in one query.
  const publish = async (observedAt = fixtureCut.observedAt) => {
    await model.refresh(
      fixtureSources,
      { ...fixtureCut, observedAt },
      AbortSignal.timeout(30_000),
      steps
    );
    stampTargets(model.db, generation(), null);
  };
  await publish();
  const { db } = model;
  for (const [key, ms] of [
    ["DEMO-1", 2 * hour],
    ["DEMO-3", 30 * minute],
  ] as const)
    db.run(
      `INSERT INTO timeline_target_hours (kind, target, hour, state, classifier_tag, ms)
        VALUES ('issue', ?, ?, 'model', '', ?)`,
      [key, to - 2 * hour, ms]
    );
  const handle = createHandler(routes({ model, store, sources: createSources({}, store) }));
  const get = async (
    path: string,
    query: Record<string, string | null> = {},
    headers: Record<string, string> = {}
  ) => {
    const params = new URLSearchParams();
    for (const [name, value] of Object.entries({ ...fixtureQuery, ...query }))
      if (value !== null) params.set(name, value);
    const requestHeaders = new Headers(headers);
    requestHeaders.set("Tailscale-User-Login", reader);
    const response = await handle(
      new Request(`http://localhost${path}?${params}`, {
        headers: requestHeaders,
      })
    );
    return { status: response.status, body: (await response.json()) as unknown };
  };
  const preparation = (surface: string, change: string, ...values: SQLQueryBindings[]) =>
    changing(db, "surface_preparations", `surface = '${surface}'`, change, ...values);
  return {
    db,
    get,
    generation,
    /** Publishes another generation; a failing step keeps its last good preparation. */
    async republish(fail: { overview?: boolean; pulls?: boolean } = {}, observedAt?: number) {
      failing.overview = fail.overview ?? false;
      failing.pulls = fail.pulls ?? false;
      try {
        await publish(observedAt);
      } finally {
        failing.overview = false;
        failing.pulls = false;
      }
    },
    flip: {
      experimentMembership: (state: "complete" | null) =>
        changing(
          db,
          "coverage",
          "source = 'experiment membership'",
          state === null
            ? "DELETE FROM coverage WHERE source = 'experiment membership'"
            : "UPDATE coverage SET state = 'complete', through = ?1, complete_through = ?1, detail = NULL WHERE source = 'experiment membership'",
          ...(state === null ? [] : [to])
        ),
      issueLinksUnknown: () =>
        changing(
          db,
          "coverage",
          "source = 'issue links'",
          "UPDATE coverage SET state = 'unknown', detail = 'Issue links could not be read.' WHERE source = 'issue links'"
        ),
      /** S2: session periods kept from another generation. */
      staleSessions: () =>
        changing(
          db,
          "generation",
          "1",
          "UPDATE generation SET session_spans_generation_id = 'older'"
        ),
      /** S2: a writer that stamped no session periods, so the checked reader refuses them. */
      noSessions: () =>
        changing(db, "generation", "1", "UPDATE generation SET session_spans_generation_id = NULL"),
      /** S3+S4: the Overview's tables are from an earlier generation, read at `observed`. */
      overviewBehind: (observed: number) =>
        preparation(
          "overview",
          `UPDATE surface_preparations SET generation_id = 'older', observed_at = ?,
            failed_at = ?, reason = 'its refresh failed: the read failed' WHERE surface = 'overview'`,
          observed,
          observedAt
        ),
      /** S3+S4: never prepared, with the earlier rows still in its tables. */
      overviewMissing: () =>
        preparation("overview", "DELETE FROM surface_preparations WHERE surface = 'overview'"),
      /** S3+S4: complete only from `completeFrom`. */
      overviewLoading: (completeFrom: number) =>
        preparation(
          "overview",
          "UPDATE surface_preparations SET complete_from = ? WHERE surface = 'overview'",
          completeFrom
        ),
      /** S5: the Pulls surface was never prepared, so its reader refuses. */
      pullsMissing: () =>
        preparation("pulls", "DELETE FROM surface_preparations WHERE surface = 'pulls'"),
      /** S5: the Pulls tables hold an earlier preparation read at `observed`, as after a failed Pulls refresh. */
      pullsBehind(observed: number) {
        const cut = changing(db, "pulls_cut", "1", "UPDATE pulls_cut SET generation = 'older'");
        const stamp = preparation(
          "pulls",
          `UPDATE surface_preparations SET generation_id = 'older', observed_at = ?,
            reason = 'its refresh failed: the read failed' WHERE surface = 'pulls'`,
          observed
        );
        return () => {
          stamp();
          cut();
        };
      },
      omitPullCredit: (number: number) =>
        changing(
          db,
          "pulls_credit",
          `repo = '${repo}' AND number = ${number}`,
          "DELETE FROM pulls_credit WHERE repo = ? AND number = ?",
          repo,
          number
        ),
      /** S5: the kept rows of pull request `number` are behind, changed at `changedAt`. */
      pullsRowsBehind: (number: number, changedAt: number) =>
        changing(
          db,
          "pulls_behind",
          "1",
          "INSERT INTO pulls_behind (repo, number, changed_at) VALUES (?, ?, ?)",
          repo,
          number,
          changedAt
        ),
      /** S5: the Pulls stamp names this generation, but its prepared cut is gone, so the reader refuses. */
      pullsCutMissing: () => changing(db, "pulls_cut", "1", "DELETE FROM pulls_cut"),
      /** S5: complete only from `completeFrom`. */
      pullsLoading: (completeFrom: number) =>
        preparation(
          "pulls",
          "UPDATE surface_preparations SET complete_from = ? WHERE surface = 'pulls'",
          completeFrom
        ),
      /** S9: the Timeline prepared no hours for this generation, so the rows show none. */
      hoursMissing: () =>
        changing(db, "timeline_work_generation", "1", "DELETE FROM timeline_work_generation"),
      /** S9: the prepared hours start at `completeFrom`, so an earlier checkpoint is not covered. */
      hoursFrom: (completeFrom: number) =>
        changing(
          db,
          "timeline_work_generation",
          "1",
          "UPDATE timeline_work_generation SET complete_from = ?",
          completeFrom
        ),
      /** S7: no transcript receipt for `host`. */
      hostMissing: (host: string) =>
        changing(
          db,
          "coverage",
          `source = 'transcripts' AND host = '${host}'`,
          "DELETE FROM coverage WHERE source = 'transcripts' AND host = ?",
          host
        ),
      /** S7: `host`'s transcripts read through `through`. */
      hostThrough: (host: string, through: number) =>
        changing(
          db,
          "coverage",
          `source = 'transcripts' AND host = '${host}'`,
          `UPDATE coverage SET through = ?1, complete_through = ?1, state = 'partial'
            WHERE source = 'transcripts' AND host = ?2`,
          through,
          host
        ),
      /** S7: `host`'s transcripts read through the cutoff but complete only through `completeThrough`, with `detail`. */
      hostPartial: (host: string, completeThrough: number, detail: string) =>
        changing(
          db,
          "coverage",
          `source = 'transcripts' AND host = '${host}'`,
          `UPDATE coverage SET through = ?1, complete_through = ?2, state = 'partial', detail = ?3
            WHERE source = 'transcripts' AND host = ?4`,
          to,
          completeThrough,
          detail,
          host
        ),
      /** S8: the latest refresh failed, and the last good generation is served. */
      refreshFailed: () =>
        changing(
          db,
          "generation",
          "1",
          "UPDATE generation SET refresh_error = 'The fixture refresh failed.'"
        ),
    },
    close: () => model.close(),
  };
}

/** A published Overview fixture: its database, its route reader and its source flips. */
export type OverviewFixture = Awaited<ReturnType<typeof overviewFixture>>;
