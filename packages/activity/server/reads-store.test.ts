import { expect, test } from "bun:test";
import { errorSchema, pageSize, type Selection, selectionParams } from "../shared/contract";
import { apiRoutes } from "../shared/routes";
import { callerHeader, createHandler, type Route } from "./http";
import { openModel, type RefreshStep } from "./model";
import { createSources } from "./sources";
import { cutHostsSql } from "./sources/cut-guard";
import { queries } from "./sources/queries";
import type { Params, StoreReader } from "./sources/store";
import { readyReplicaProjection } from "./sources/store.fixture";
import type { Sources } from "./sources/types";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import { beforeChangeCase } from "./surfaces/change-effect/test-case";
import { refresh as experimentRefresh } from "./surfaces/experiment";
import { refresh as overviewRefresh } from "./surfaces/overview";
import { dispatch, epoch, sourceReader } from "./surfaces/overview/checkin/fixture";
import { checkinHistorySql, checkinWindowSql } from "./surfaces/overview/checkin/storage";
import { workSnapshotsSql } from "./surfaces/overview/work/source";
import { preparePulls } from "./surfaces/pulls/schema";
import { refresh as timelineRefresh } from "./surfaces/timeline";
import {
  skillCallsQuery,
  skillHistoryCallsQuery,
  skillPriorCallsQuery,
  transcriptSubagentsQuery,
  workflowSkillSessionsQuery,
} from "./surfaces/timeline/skills";

const from = epoch;
const to = from + 86_400_000;
const minute = 60_000;
const window = { from: new Date(from).toISOString(), to: new Date(to).toISOString() };
const headers = { [callerHeader]: "reader@example.invalid", "Content-Type": "application/json" };
const host = "host-a";
const project = "DEMO";
const root = "DEMO-1";
const experiment = "observed-trial";
const secondExperiment = "observed-trial-b";
const repo = "owner/name";
const pad = (index: number) => String(index).padStart(2, "0");
const pageAndOne = Array.from({ length: pageSize + 1 }, (_, index) => index);

type Scope = Selection["scope"];
const scopes = {
  all: { kind: "all" },
  project: { kind: "project", project },
  roots: { kind: "roots", roots: [root] },
  experiments: { kind: "experiments", ids: [experiment] },
} satisfies { [Kind in Scope["kind"]]: Extract<Scope, { kind: Kind }> };
const selections = {
  ...scopes,
  twoExperiments: { kind: "experiments", ids: [experiment, secondExperiment] },
} satisfies Record<string, Scope>;
type SelectionName = keyof typeof selections;
const selectionNames = Object.keys(selections) as SelectionName[];

const issues = [root, ...pageAndOne.map((index) => `DEMO-${index + 2}`)];
const workers = pageAndOne.map((index) => `worker-${pad(index)}`);
const leads = pageAndOne.map((index) => ({
  sessionId: `lead-${pad(index)}`,
  role: `role-${pad(index)}`,
}));
const members = [
  ...workers.map((sessionId) => ({ issueKey: root, sessionId, role: "worker" })),
  ...leads.map(({ sessionId, role }) => ({ issueKey: root, sessionId, role })),
  ...issues
    .slice(1)
    .map((issueKey) => ({ issueKey, sessionId: `${issueKey}-worker`, role: "worker" })),
];
const leadSessions = new Set(leads.map(({ sessionId }) => sessionId));
const experimentMembers = new Map([
  [experiment, new Set([...workers, ...leadSessions])],
  [secondExperiment, leadSessions],
]);
const session = workers[0] ?? "";
const parent = workers[1] ?? "";

const sources: Sources = {
  async *issues() {
    for (const key of issues)
      yield {
        key,
        project,
        title: `Issue ${key}`,
        status: "todo",
        ancestors: key === root ? [] : [root],
      };
  },
  async *memberships() {
    for (const { issueKey, sessionId, role } of members)
      yield {
        issueKey,
        host,
        sessionId,
        title: null,
        role,
        startedAt: from,
        endedAt: to,
        evidence: ["title"],
      };
  },
  experimentHosts: { modern: host, legacy: null },
  async *experiments() {
    for (const [experimentId, sessions] of experimentMembers)
      for (const { sessionId, role } of members)
        if (sessions.has(sessionId))
          yield {
            experimentId,
            host,
            sessionId,
            title: null,
            role,
            startedAt: from,
            endedAt: to,
            evidence: "experiment_path",
          };
  },
  async *activity() {
    for (const { sessionId } of members) yield { host, sessionId, at: from + minute, count: 1 };
  },
  async *transcriptSpans() {
    for (const { sessionId } of members) yield { host, sessionId, from, to: from + minute };
  },
  async *intervals() {},
  async *markers() {
    for (const index of pageAndOne)
      yield {
        issueKey: root,
        id: `marker-${pad(index)}`,
        at: from + (index + 1) * minute,
        kind: "note",
        label: `Marker ${index}`,
        href: null,
        host,
        sessionId: session,
      };
  },
  async coverage() {
    return ["transcripts", "intervals"].map((source) => ({
      source,
      host,
      through: to,
      completeThrough: to,
      state: "complete" as const,
      detail: null,
    }));
  },
  async transcript() {
    return [];
  },
};

const storedSessions = new Set(members.map(({ sessionId }) => sessionId));
const subagents = new Map([[parent, [{ sessionId: session, role: "worker" }]]]);
const transcriptEntries = pageAndOne.map((index) => ({
  at: from + (index + 1) * minute,
  id: `entry-${pad(index)}`,
  kind: "assistant",
  text: `Entry ${index}`,
}));
const checkinRecords = sourceReader(
  pageAndOne.map((index) =>
    dispatch(
      String(index + 1),
      "comment.created",
      (index + 1) * minute,
      { id: `comment-${index}`, body: `Comment ${index}` },
      { issueKey: root }
    )
  )
);
const issueSnapshots = issues.map((key, index) => ({
  key,
  project,
  event: String(index + 1),
  at: from - 60 * minute,
  observedAt: from - 60 * minute,
  type: "issue.created",
  title: `Issue ${key}`,
  status: "todo",
  owner: null,
  priority: 0,
  resolvedPriority: 0,
  claimed: false,
  ancestors: key === root ? [] : [root],
  blockers: [],
  labels: [],
}));

const transcriptState = (params: Params) =>
  storedSessions.has(String(params.session)) ? "present" : "absent";

async function* answer<T>(
  sql: string,
  params: Params,
  decode: (raw: unknown) => T,
  signal: AbortSignal
): AsyncGenerator<T> {
  if (sql === checkinHistorySql || sql === checkinWindowSql) {
    yield* checkinRecords(sql, params, decode, signal);
  } else if (sql === workSnapshotsSql) {
    for (const row of issueSnapshots) yield decode(row);
  } else if (sql === cutHostsSql) {
    if ([params.hosts].flat().includes(host))
      yield decode({ host, state: "committed", loads: 1, batch: 1, at: from, block: 1, hash: "1" });
  } else if (sql.includes("FROM events.activity_replica_status_v1")) {
    yield decode(readyReplicaProjection);
  } else if (sql.startsWith("/* experiment:tool-cut */")) {
    if ([params.hosts].flat().includes(host)) yield decode({ rows: 0 });
  } else if (sql === queries.transcript) {
    if (!storedSessions.has(String(params.session))) return;
    const after = Number(params.hasAfter) === 1;
    const afterAt = Number(params.afterAt);
    const afterId = String(params.afterId);
    const page = transcriptEntries.filter(
      ({ at, id }) =>
        at >= Number(params.from) &&
        at < Number(params.to) &&
        (!after || at > afterAt || (at === afterAt && id > afterId))
    );
    for (const row of page.slice(0, Number(params.limit))) yield decode(row);
  } else if (
    sql === skillCallsQuery ||
    sql === skillPriorCallsQuery ||
    sql === skillHistoryCallsQuery
  ) {
    yield decode({
      sessionId: params.session,
      callsObserved: 0,
      candidates: [],
      changed: 0,
      payload: null,
      appended: 0,
      transcript: transcriptState(params),
      undated: 0,
      replaced: 0,
      offerReplaced: 0,
    });
  } else if (sql === workflowSkillSessionsQuery) {
    yield decode({ host: "", sessionId: "", role: null, replaced: 0, transcriptUnproved: 0 });
  } else if (sql === transcriptSubagentsQuery || sql.trimEnd().endsWith("FROM visible_children")) {
    const visible = (subagents.get(String(params.session)) ?? []).filter(
      ({ sessionId }) => params.child === "" || sessionId === params.child
    );
    const offset = Number(params.offset);
    for (const row of visible.slice(offset, offset + Number(params.limit)))
      yield decode({
        ...row,
        total: null,
        transcript: null,
        loading: 0,
        replaced: 0,
        contradicts: 0,
      });
    yield decode({
      sessionId: "",
      role: null,
      total: visible.length,
      transcript: sql === transcriptSubagentsQuery ? transcriptState(params) : null,
      loading: 0,
      replaced: 0,
      contradicts: 0,
    });
  }
}

const pullsStep: RefreshStep = {
  surface: "pulls",
  async prepare(cut) {
    const observedAt = cut.observedAt ?? cut.to;
    return (db, generation) => {
      for (const index of pageAndOne) {
        const number = index + 1;
        const at = from + number * minute;
        db.run(
          `INSERT INTO pulls_credit (repo, number, issue_key, project, terminal, terminal_at)
          VALUES (?, ?, ?, ?, NULL, NULL)`,
          [repo, number, root, project]
        );
        db.run(
          "INSERT INTO pulls_load (repo, number, window_from, earliest) VALUES (?, ?, ?, NULL)",
          [repo, number, cut.from]
        );
        db.run(
          `INSERT INTO pulls_snapshot
            (repo, number, id, title, search, state, updated, merged_at, received, head_sha)
          VALUES (?, ?, ?, ?, ?, 'open', ?, NULL, ?, NULL)`,
          [
            repo,
            number,
            `snapshot-${number}`,
            `Pull ${number}`,
            `${repo}#${number} pull ${number}`,
            at,
            at + 5_000,
          ]
        );
        db.run(
          `INSERT INTO pulls_event (repo, number, undated, timeline, id, visible, received, until,
            unknown_from, kind, label, outcome, revision, run_id, attempt)
          VALUES (?, 1, 0, ?, ?, ?, ?, NULL, NULL, 'decision', 'label', 'commented', NULL, NULL, NULL)`,
          [repo, at, `decision:${number}`, at + 5_000, at + 5_000]
        );
      }
      preparePulls(db, { generation, captured: observedAt, observedAt }, "all");
      return undefined;
    };
  },
};

const fromAnswer = "the cursor, section and group of an earlier answer";
type Sample = ((kind: Scope["kind"]) => string | undefined) | typeof fromAnswer;

interface Asked {
  route: string;
  scope: SelectionName;
  page: "first" | "next";
  status: number;
  code: string | null;
  read: boolean;
  declared: boolean;
  sent: readonly string[];
}

function nextPages(path: string, body: unknown) {
  const found: { path: string; fields: Record<string, string> }[] = [];
  const walk = (value: unknown, keys: readonly string[]) => {
    if (Array.isArray(value)) {
      for (const item of value) walk(item, keys);
      return;
    }
    if (value === null || typeof value !== "object") return;
    const fields = Object.fromEntries(Object.entries(value));
    if (typeof fields.next === "string") {
      const cursor = { cursor: fields.next };
      if (path === apiRoutes.overviewCheckin)
        found.push({
          path: apiRoutes.overviewCheckinPage,
          fields: {
            ...cursor,
            section: keys[0] ?? "",
            ...(typeof fields.reason === "string" && { reason: fields.reason }),
          },
        });
      else if (path === apiRoutes.overview || path === apiRoutes.overviewWork)
        found.push({
          path:
            keys.at(-1) === "shouldMove"
              ? apiRoutes.overviewShouldMovePage
              : apiRoutes.overviewWorkPage,
          fields: cursor,
        });
      else found.push({ path, fields: cursor });
    }
    for (const [key, item] of Object.entries(fields))
      if (key !== "next") walk(item, [...keys, key]);
  };
  walk(body, []);
  return found;
}

async function observe() {
  let current: string | null = null;
  const reads = new Set<string>();
  const store: StoreReader = Object.assign(
    <T>(sql: string, params: Params, decode: (raw: unknown) => T, signal: AbortSignal) => {
      if (current !== null) reads.add(current);
      return answer(sql, params, decode, signal);
    },
    {
      async proveReplica() {
        if (current !== null) reads.add(current);
      },
    }
  );
  const modules = await loadSurfaceModules();
  const registry = registerSurfaces(modules, store);
  const model = openModel(
    ":memory:",
    modules.flatMap(({ migrations }) => migrations ?? [])
  );
  try {
    const { id: generation } = await model.refresh(
      sources,
      { from, to, observedAt: to },
      new AbortController().signal,
      [...timelineRefresh(), ...overviewRefresh(store), ...experimentRefresh(store), pullsStep]
    );
    const samples: Record<string, Sample> = {
      issue: (kind) => (kind === "experiments" ? undefined : root),
      experimentId: (kind) => (kind === "experiments" ? experiment : undefined),
      generation: () => generation,
      host: () => host,
      session: () => session,
      parent: () => parent,
      role: () => "worker",
      period: () => "window",
      offset: () => "0",
      limit: () => String(pageSize),
      visibilityRevision: () => "1",
      since: () => window.from,
      observedAt: () => window.to,
      repository: () => repo,
      repo: () => repo,
      number: () => "1",
      q: () => "pull",
      state: () => "open",
      sort: () => "reviews",
      order: () => "desc",
      view: () => "all",
      cursor: fromAnswer,
      section: fromAnswer,
      reason: fromAnswer,
    };
    const routes = registry.routes({ model, sources: createSources({}, store) });
    const handle = createHandler(routes);
    const byPath = new Map(routes.map((route) => [route.path, route]));
    const asked: Asked[] = [];
    const problems: string[] = [];
    const ask = async (
      route: Route,
      selected: SelectionName,
      page: Asked["page"],
      given: Record<string, string> = {}
    ) => {
      const scope: Scope = selections[selected];
      const method = route.method ?? "GET";
      const name = `${method} ${route.path}`;
      const query =
        route.usesSelection === false ? new URLSearchParams() : selectionParams({ scope, window });
      for (const { name: field } of route.parameters ?? []) {
        const sample = samples[field];
        if (sample === undefined)
          problems.push(`${name} declares ${field} and the test has no sample value for it`);
        else if (sample !== fromAnswer) {
          const value = sample(scope.kind);
          if (value !== undefined) query.set(field, value);
        }
      }
      for (const [field, value] of Object.entries(given)) query.set(field, value);
      if (route.requestSchema && !route.requestSchema.safeParse(beforeChangeCase).success)
        problems.push(`${name} takes a request body that the test's sample body does not fit`);
      const key = `${asked.length} ${name}`;
      current = key;
      const response = await handle(
        new Request(`http://localhost${route.path}?${query}`, {
          method,
          headers,
          body: method === "GET" ? undefined : JSON.stringify(beforeChangeCase),
        })
      );
      const body: unknown = await response.json();
      asked.push({
        route: name,
        scope: selected,
        page,
        status: response.status,
        code: errorSchema.safeParse(body).data?.error.code ?? null,
        read: reads.has(key),
        declared: route.readsStore === true,
        sent: [...query.keys()],
      });
      current = null;
      return body;
    };
    const accepts = (route: Route, selected: SelectionName) =>
      selections[selected].kind !== "experiments" || route.experiments === true;
    for (const route of routes) {
      if (route.parameters?.some(({ name, required }) => name === "cursor" && required)) continue;
      for (const selected of selectionNames) {
        if (!accepts(route, selected)) continue;
        for (const next of nextPages(route.path, await ask(route, selected, "first"))) {
          const target = byPath.get(next.path);
          if (target) await ask(target, selected, "next", next.fields);
          else
            problems.push(
              `${route.path} answered a next cursor for ${next.path}, which no route serves`
            );
        }
      }
    }
    for (const route of routes) {
      const name = `${route.method ?? "GET"} ${route.path}`;
      const own = asked.filter((entry) => entry.route === name);
      for (const selected of selectionNames)
        if (accepts(route, selected) && !own.some(({ scope }) => scope === selected))
          problems.push(`${name} was never asked in the ${selected} scope`);
      for (const { name: field } of route.parameters ?? [])
        if (own.length > 0 && !own.some(({ sent }) => sent.includes(field)))
          problems.push(`${name} declares ${field} and no request sent it`);
    }
    return { asked, problems: [...new Set(problems)] };
  } finally {
    model.close();
  }
}

interface Refusal {
  route: string;
  scopes: readonly SelectionName[];
  status: number;
  code: string;
  reason: string;
}

const reviewedRefusals: readonly Refusal[] = [
  {
    route: `GET ${apiRoutes.changeEffectMerge}`,
    scopes: ["all", "project", "roots"],
    status: 404,
    code: "change_effect_merge_not_found",
    reason: "the sample store holds no merge receipt; the route reads the store before it refuses",
  },
  {
    route: `GET ${apiRoutes.experiment}`,
    scopes: ["all", "project", "roots"],
    status: 400,
    code: "experiment_scope",
    reason: "it reads only an experiment scope and refuses others before any data or store read",
  },
  {
    route: `GET ${apiRoutes.timelineMarkers}`,
    scopes: ["experiments", "twoExperiments"],
    status: 404,
    code: "markers_unavailable",
    reason: "an experiment has no issue markers; it refuses before any data read",
  },
];

test("the routes that read the transcript store are the routes that declare readsStore, asked in each selection they accept (one experiment and two among them) and on a next page; each answer is 200 or a reviewed refusal, as a refusal before a store read hides that read", async () => {
  const { asked, problems } = await observe();
  const met = new Set<Refusal>();
  for (const entry of asked) {
    if (entry.status === 200) continue;
    const refusal = reviewedRefusals.find(
      ({ route, scopes: kinds, status, code }) =>
        route === entry.route &&
        kinds.includes(entry.scope) &&
        status === entry.status &&
        code === entry.code
    );
    if (refusal) met.add(refusal);
    else
      problems.push(
        `${entry.route} (${entry.scope} scope, ${entry.page} page) answered ${entry.status} ${entry.code}, which is no reviewed refusal`
      );
  }
  for (const refusal of reviewedRefusals)
    if (!met.has(refusal))
      problems.push(`${refusal.route} no longer answers ${refusal.status} ${refusal.code}`);
  for (const { route, scope, page, read, declared } of asked)
    if (read && !declared)
      problems.push(
        `${route} reads the store and does not declare readsStore (${scope} scope, ${page} page)`
      );
  for (const route of new Set(asked.filter(({ declared }) => declared).map(({ route }) => route)))
    if (!asked.some((entry) => entry.route === route && entry.read))
      problems.push(`${route} declares readsStore and read no store`);
  expect(problems).toEqual([]);
});
