import { afterAll, beforeAll, expect, test } from "bun:test";
import { z } from "zod";
import {
  errorSchema,
  pageSize,
  type Selection,
  SelectionError,
  scopeSchema,
  selectionFrom,
  selectionParams,
  selectionSchema,
} from "../shared/contract";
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
import {
  checkinSectionSchema,
  doneRows,
  groupRows,
  notMergedReasonSchema,
  notMergedReasons,
} from "./surfaces/overview/checkin/contract";
import { dispatch, epoch, sourceReader } from "./surfaces/overview/checkin/fixture";
import { checkinHistorySql, checkinWindowSql } from "./surfaces/overview/checkin/storage";
import { workSnapshotsSql } from "./surfaces/overview/work/source";
import {
  pullDetailViewSchema,
  pullOrderSchema,
  pullSortSchema,
  pullStateSchema,
} from "./surfaces/pulls/contract";
import { preparePulls } from "./surfaces/pulls/schema";
import { refresh as timelineRefresh } from "./surfaces/timeline";
import {
  skillCallsQuery,
  skillHistoryCallsQuery,
  skillPriorCallsQuery,
  transcriptSubagentsQuery,
  workflowSkillSessionsQuery,
} from "./surfaces/timeline/skills";

/*
 * A route that reads the transcript store must declare readsStore, so that the read pool keeps a
 * worker free of store reads. Each row below asks one route in these cells and records whether
 * each request read the store:
 * - every selection form the contract accepts: each scope kind with one, two and more than a page
 *   of keys, the default scope, each window (both bounds, each rolling length, none); a route that
 *   takes no experiment scope is not asked in one, as the router refuses it;
 * - in each form, every declared parameter sent; in each form that writes out a scope with one or
 *   two keys and both window bounds, also only the required parameters, each optional one left
 *   out, the required ones and each optional one, each other value of an enumerated parameter,
 *   and a row parameter outside its scope kind;
 * - the next page of each answer to every parameter or to a value, and the routes that continue
 *   a list of an answer: each list of those answers in a form with the variations above, else the
 *   first list each continuing route takes;
 * - in a form with no next page asked, as its data cannot fill a page or its first page is a
 *   reviewed refusal, a next page with another form's cursor moved to it.
 * The sample data fills a second page of every list these routes page.
 */

const from = epoch;
const to = from + 86_400_000;
const minute = 60_000;
const window = { from: new Date(from).toISOString(), to: new Date(to).toISOString() };
const since = new Date(from + 60 * minute).toISOString();
const headers = { [callerHeader]: "reader@example.invalid", "Content-Type": "application/json" };
const host = "host-a";
const project = "DEMO";
const repo = "owner/name";
const pad = (index: number) => String(index).padStart(2, "0");
const pageAndOne = Array.from({ length: pageSize + 1 }, (_, index) => index);

type Scope = Selection["scope"];
const issues = Array.from({ length: pageSize + 2 }, (_, index) => `DEMO-${index + 1}`);
const [root = "", secondRoot = "", waiting = "", blocker = ""] = issues;
const experiments = [
  "observed-trial",
  "observed-trial-b",
  ...Array.from({ length: pageSize }, (_, index) => `observed-trial-${pad(index)}`),
];
const [experiment = "", secondExperiment = ""] = experiments;
const workers = pageAndOne.map((index) => `worker-${pad(index)}`);
const leads = pageAndOne.map((index) => ({
  sessionId: `lead-${pad(index)}`,
  role: `role-${pad(index)}`,
}));
const session = workers[0] ?? "";
const parent = workers[1] ?? "";
const members = [
  ...workers.map((sessionId) => ({ issueKey: root, sessionId, role: "worker" })),
  ...leads.map(({ sessionId, role }) => ({ issueKey: root, sessionId, role })),
  ...issues
    .slice(1)
    .map((issueKey) => ({ issueKey, sessionId: `${issueKey}-worker`, role: "worker" })),
  // The second root holds the sample session and its parent, so a row of either root reads them.
  ...[session, parent].map((sessionId) => ({ issueKey: secondRoot, sessionId, role: "worker" })),
];
const roles = new Map(members.map(({ sessionId, role }) => [sessionId, role]));
const leadSessions = leads.map(({ sessionId }) => sessionId);
const experimentMembers = new Map<string, readonly string[]>([
  [experiment, [...workers, ...leadSessions]],
  [secondExperiment, [session, parent, ...leadSessions]],
  ...experiments.slice(2).map((id, index): [string, string[]] => [id, [workers[index] ?? ""]]),
]);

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
      for (const sessionId of sessions)
        yield {
          experimentId,
          host,
          sessionId,
          title: null,
          role: roles.get(sessionId) ?? null,
          startedAt: from,
          endedAt: to,
          evidence: "experiment_path",
        };
  },
  async *activity() {
    for (const sessionId of roles.keys()) yield { host, sessionId, at: from + minute, count: 1 };
  },
  async *transcriptSpans() {
    for (const sessionId of roles.keys()) yield { host, sessionId, from, to: from + minute };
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

const subagents = new Map([[parent, [{ sessionId: session, role: "worker" }]]]);
const transcriptEntries = pageAndOne.map((index) => ({
  at: from + (index + 1) * minute,
  id: `entry-${pad(index)}`,
  kind: "assistant",
  text: `Entry ${index}`,
}));
// Each check-in section has more rows than its first page: summaries before the sample
// checkpoint (the latest of each issue), decisions after it (both are changes), and issues done
// after it.
const checkinRecords = sourceReader([
  ...pageAndOne.map((index) =>
    dispatch(
      String(index + 1),
      "comment.created",
      (index + 1) * minute,
      { id: `summary-${index}`, body: `Status update: step ${index}` },
      { issueKey: issues[index] }
    )
  ),
  ...pageAndOne.map((index) =>
    dispatch(
      String(1_000 + index),
      "comment.created",
      (61 + index) * minute,
      { id: `decision-${index}`, body: `Please decide: option ${index}` },
      { issueKey: root }
    )
  ),
  ...issues
    .slice(-(doneRows + 1))
    .map((issueKey, index) =>
      dispatch(
        String(2_000 + index),
        "issue.updated",
        (61 + index) * minute,
        { status: "done" },
        { issueKey }
      )
    ),
]);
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
  // An open prerequisite holds the pull requests credited to the waiting issue.
  blockers: key === waiting ? [blocker] : [],
  labels: [],
}));

const transcriptState = (params: Params) =>
  roles.has(String(params.session)) ? "present" : "absent";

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
    if (!roles.has(String(params.session))) return;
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

/** Open pull requests of every Not merged reason: more than a group's first rows of each, and of
 * one reason more than a page of the open list. Pull request 1 has more than a page of events. */
const pulls = notMergedReasons
  .flatMap((reason) =>
    Array<typeof reason>(reason === "no_approval" ? pageSize + 1 : groupRows + 1).fill(reason)
  )
  .map((reason, index) => ({ reason, number: index + 1 }));

const pullsStep: RefreshStep = {
  surface: "pulls",
  async prepare(cut) {
    const observedAt = cut.observedAt ?? cut.to;
    return (db, generation) => {
      const event = db.query(`INSERT INTO pulls_event (repo, number, undated, timeline, id, visible,
          received, until, unknown_from, kind, label, outcome, revision, run_id, attempt)
        VALUES (?, ?, 0, ?, ?, ?, ?, NULL, NULL, ?, ?, ?, ?, ?, ?)`);
      const decision = (number: number, at: number, id: string, outcome: string) =>
        event.run(
          repo,
          number,
          at,
          id,
          at + 5_000,
          at + 5_000,
          "decision",
          "reviewer",
          outcome,
          null,
          null,
          null
        );
      for (const { reason, number } of pulls) {
        const at = from + number * minute;
        const head = `head-${number}`;
        db.run(
          `INSERT INTO pulls_credit (repo, number, issue_key, project, terminal, terminal_at)
          VALUES (?, ?, ?, ?, NULL, NULL)`,
          [repo, number, reason === "waits_for_issue" ? waiting : root, project]
        );
        db.run(
          "INSERT INTO pulls_load (repo, number, window_from, earliest) VALUES (?, ?, ?, NULL)",
          [repo, number, cut.from]
        );
        db.run(
          `INSERT INTO pulls_snapshot
            (repo, number, id, title, search, state, updated, merged_at, received, head_sha)
          VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)`,
          [
            repo,
            number,
            `snapshot-${number}`,
            `Pull ${number}`,
            `${repo}#${number} pull ${number}`,
            reason === "draft" ? "draft" : "open",
            at,
            at + 5_000,
            head,
          ]
        );
        if (reason === "failing_check")
          event.run(
            repo,
            number,
            at,
            `job:${number}`,
            at + 5_000,
            at + 5_000,
            "job",
            "build",
            "failure",
            head,
            `run-${number}`,
            1
          );
        if (reason === "changes_requested")
          decision(number, at, `decision:review-${number}`, "changes_requested");
        if (reason === "approved") decision(number, at, `decision:review-${number}`, "approved");
        // A dismissal of the only review leaves the decision unknown.
        if (reason === "reason_not_known")
          decision(number, at, `dismissal:review-${number}`, "dismissed");
        // A change request whose later approval is dismissed: the decision is the change request,
        // and the approval still clears the review hold.
        if (reason === "no_recorded_reason") {
          decision(number, at, `decision:first-${number}`, "changes_requested");
          decision(number, at + 1_000, `decision:second-${number}`, "approved");
          decision(number, at + 2_000, `dismissal:second-${number}`, "dismissed");
        }
        if (reason === "out_of_queue")
          db.run(
            `INSERT INTO pulls_queue (repo, number, received, id, action, reason, native)
            VALUES (?, ?, ?, ?, 'dequeued', 'CI_FAILURE', ?)`,
            [repo, number, at + 5_000, `queue-${number}`, at]
          );
      }
      for (const index of pageAndOne) {
        const at = from + (index + 1) * minute;
        decision(1, at, `comment:${index + 1}`, "commented");
      }
      preparePulls(db, { generation, captured: observedAt, observedAt }, "all");
      return undefined;
    };
  },
};

/** A selection as the router reads it from a query string. */
interface Form {
  name: string;
  query: string;
  selection: Selection;
  /** Each parameter's cells are asked in this form: a contract scope as `selectionParams` writes
   * it, with one or two keys, and both window bounds. Other forms get every parameter only. */
  varied: boolean;
}

/** The sample keys of each scope field; an array field takes one, two, or more than a page. */
const scopeKeys: Record<string, readonly string[]> = {
  roots: issues,
  ids: experiments,
  project: [project],
};
const keyCounts = [1, 2, pageSize + 1];

/** Every scope kind of the contract, with each count of keys. */
function contractScopes(problems: string[]): Scope[] {
  const found: Scope[] = [];
  for (const option of scopeSchema.options) {
    let candidates: Record<string, unknown>[] = [{}];
    for (const [field, schema] of Object.entries(option.shape)) {
      const keys = scopeKeys[field] ?? [];
      let values: unknown[] = [];
      if (schema instanceof z.ZodLiteral) values = [...schema.values];
      else if (schema instanceof z.ZodArray)
        values = keyCounts.map((count) => keys.slice(0, count));
      else values = keys.slice(0, 1);
      if (values.length === 0 || (schema instanceof z.ZodArray && keys.length < pageSize + 1))
        problems.push(`the contract's scope field ${field} has too few sample keys`);
      candidates = candidates.flatMap((candidate) =>
        values.map((value) => ({ ...candidate, [field]: value }))
      );
    }
    for (const candidate of candidates) {
      const parsed = scopeSchema.safeParse(candidate);
      if (parsed.success) found.push(parsed.data);
      else problems.push(`the sample scope ${JSON.stringify(candidate)} does not fit the contract`);
    }
  }
  return found;
}

/** Every window kind of the contract: the sample bounds, and each value of a rolling length. */
function contractWindows(problems: string[]): Selection["window"][] {
  const found: Selection["window"][] = [];
  const union = selectionSchema.shape.window;
  for (const option of union.options) {
    let candidates: Record<string, unknown>[] = [{}];
    for (const [field, schema] of Object.entries(option.shape)) {
      if (!(schema instanceof z.ZodLiteral)) {
        candidates = [window];
        break;
      }
      candidates = candidates.flatMap((candidate) =>
        [...schema.values].map((value) => ({ ...candidate, [field]: value }))
      );
    }
    for (const candidate of candidates) {
      const parsed = union.safeParse(candidate);
      if (parsed.success) found.push(parsed.data);
      else
        problems.push(`the sample window ${JSON.stringify(candidate)} does not fit the contract`);
    }
  }
  return found;
}

function formName(search: URLSearchParams) {
  const fields = [...new Set(search.keys())].filter((field) => field !== "to");
  if (fields.length === 0) return "no selection field";
  return fields
    .map((field) => {
      const values = search.getAll(field);
      if (field === "from") return "from and to";
      return values.length > 1 ? `${values.length} ${field}` : `${field}=${values[0]}`;
    })
    .join(", ");
}

/**
 * Each selection form the router accepts: each scope with each window, as `selectionParams`
 * writes it, and each form left after removing a field the contract can leave out.
 */
function selectionForms(problems: string[]): Form[] {
  const forms = new Map<string, Form>();
  const add = (search: URLSearchParams, varied: boolean) => {
    const query = search.toString();
    const known = forms.get(query);
    if (known) {
      known.varied ||= varied;
      return;
    }
    let selection: Selection;
    try {
      selection = selectionFrom(search);
    } catch (cause) {
      if (cause instanceof SelectionError) return;
      throw cause;
    }
    forms.set(query, { name: formName(search), query, selection, varied });
    for (const field of new Set(search.keys())) {
      const fewer = new URLSearchParams(search);
      fewer.delete(field);
      add(fewer, false);
    }
  };
  const windows = contractWindows(problems);
  for (const scope of contractScopes(problems)) {
    const keys = Math.max(...Object.values(scope).map((value) => [value].flat().length));
    for (const each of windows)
      add(selectionParams({ scope, window: each }), keys <= 2 && "from" in each);
  }
  return [...forms.values()];
}

let generation = "";
/**
 * The values each declared parameter is asked with in a selection form; the first is its value in
 * the other cells. An empty list: the parameter does not apply in that form's scope kind.
 */
type Values = (form: Form) => readonly string[];
const fromAnswer = "the cursor, section and group of an earlier answer";
const samples: Record<string, Values | typeof fromAnswer> = {
  issue: ({ selection: { scope } }) =>
    scope.kind === "experiments" ? [] : scope.kind === "roots" ? scope.roots.slice(0, 2) : [root],
  experimentId: ({ selection: { scope } }) =>
    scope.kind === "experiments" ? scope.ids.slice(0, 2) : [],
  generation: () => [generation],
  host: () => [host],
  session: () => [session],
  parent: () => [parent],
  role: () => ["worker"],
  // The Skills route parses its period with an enumeration of its own.
  period: () => ["window", "before"],
  // The first page and the next one.
  offset: () => ["0", String(pageSize)],
  limit: () => [String(pageSize)],
  visibilityRevision: () => ["1"],
  since: () => [since],
  observedAt: () => [window.to],
  repository: () => [repo],
  repo: () => [repo],
  number: () => ["1"],
  q: () => ["pull"],
  state: () => pullStateSchema.options,
  sort: () => pullSortSchema.options,
  order: () => pullOrderSchema.options,
  view: () => pullDetailViewSchema.options,
  cursor: fromAnswer,
  section: fromAnswer,
  reason: fromAnswer,
};
/** Each value a route accepts for a parameter whose value comes from an earlier answer. */
const answeredValues: Record<string, readonly string[]> = {
  section: checkinSectionSchema.options,
  reason: notMergedReasonSchema.options,
};
/** A row parameter's value in a scope kind that does not take it. */
const outsideScope: Record<string, string> = { issue: root, experimentId: experiment };

const everyParameter = "every parameter";
interface Cell {
  name: string;
  given: Record<string, string>;
  /** The answer must be 200 or a reviewed refusal; otherwise a 400 counts as a refused cell. */
  strict: boolean;
  /** Follow the answer's own next page, and in a varied form every list another route
   * continues; otherwise only the first list of each continuing route. */
  follow: boolean;
}

/** The cells of a route in a form: every parameter, and in a varied form each variation. */
function cellsFor(route: Route, form: Form, problems: string[]): Cell[] {
  const values = new Map<string, readonly string[]>();
  for (const { name } of route.parameters ?? []) {
    const sample = samples[name];
    if (sample === undefined)
      problems.push(`${address(route)} declares ${name} and the test has no sample value for it`);
    else if (sample !== fromAnswer) values.set(name, sample(form));
  }
  const base: Record<string, string> = {};
  for (const [name, [first]] of values) if (first !== undefined) base[name] = first;
  const cells: Cell[] = [{ name: everyParameter, given: base, strict: true, follow: true }];
  if (!form.varied) return cells;
  const required = new Set(
    (route.parameters ?? []).filter(({ required }) => required).map(({ name }) => name)
  );
  const minimal = Object.fromEntries(Object.entries(base).filter(([name]) => required.has(name)));
  cells.push({
    name: "only the required parameters",
    given: minimal,
    strict: false,
    follow: false,
  });
  for (const [name, value] of Object.entries(base)) {
    if (required.has(name)) continue;
    const without = Object.fromEntries(Object.entries(base).filter(([field]) => field !== name));
    cells.push({ name: `without ${name}`, given: without, strict: false, follow: false });
    cells.push({
      name: `the required parameters and ${name}`,
      given: { ...minimal, [name]: value },
      strict: false,
      follow: false,
    });
  }
  for (const [name, list] of values) {
    for (const value of list.slice(1))
      cells.push({
        name: `${name}=${value}`,
        given: { ...base, [name]: value },
        strict: true,
        follow: true,
      });
    const outside = outsideScope[name];
    if (list.length === 0 && outside !== undefined)
      cells.push({
        name: `${name} outside its scope kind`,
        given: { ...base, [name]: outside },
        strict: false,
        follow: false,
      });
  }
  return cells;
}

/**
 * The page route that continues a list of a parent route's answer, by the list's keys. A next
 * cursor of any other answer continues its own route.
 */
const continuations: readonly {
  parents: readonly string[];
  page: string;
  fields: (keys: readonly string[], list: Record<string, unknown>) => Record<string, string> | null;
}[] = [
  {
    parents: [apiRoutes.overviewCheckin],
    page: apiRoutes.overviewCheckinPage,
    fields: (keys, list) => ({
      section: keys[0] ?? "",
      ...(typeof list.reason === "string" && { reason: list.reason }),
    }),
  },
  {
    parents: [apiRoutes.overview, apiRoutes.overviewWork],
    page: apiRoutes.overviewShouldMovePage,
    fields: (keys) => (keys.at(-1) === "shouldMove" ? {} : null),
  },
  {
    parents: [apiRoutes.overview, apiRoutes.overviewWork],
    page: apiRoutes.overviewWorkPage,
    fields: (keys) => (keys.at(-1) === "shouldMove" ? null : {}),
  },
];

function nextPages(path: string, body: unknown) {
  const found: { path: string; fields: Record<string, string> }[] = [];
  const pages = continuations.filter(({ parents }) => parents.includes(path));
  const walk = (value: unknown, keys: readonly string[]) => {
    if (Array.isArray(value)) {
      for (const item of value) walk(item, keys);
      return;
    }
    if (value === null || typeof value !== "object") return;
    const list = Object.fromEntries(Object.entries(value));
    if (typeof list.next === "string") {
      const cursor = { cursor: list.next };
      if (pages.length === 0) found.push({ path, fields: cursor });
      for (const { page, fields } of pages) {
        const more = fields(keys, list);
        if (more) found.push({ path: page, fields: { ...cursor, ...more } });
      }
    }
    for (const [key, item] of Object.entries(list)) if (key !== "next") walk(item, [...keys, key]);
  };
  walk(body, []);
  return found;
}

/**
 * A cursor names the selection it continues by its scope and window; this one, moved to another
 * selection, continues the same list there. Undefined when the cursor names neither.
 */
function moveCursor(cursor: string, donor: Selection, target: Selection) {
  const swaps = [
    [JSON.stringify(donor.scope), JSON.stringify(target.scope)],
    [JSON.stringify(donor.window), JSON.stringify(target.window)],
  ] as const;
  let moved = false;
  const swap = (value: unknown): unknown => {
    if (Array.isArray(value)) return value.map(swap);
    if (typeof value !== "string") return value;
    let text = value;
    for (const [before, after] of swaps)
      if (text.includes(before)) {
        moved = true;
        text = text.split(before).join(after);
      }
    return text;
  };
  let fields: unknown;
  try {
    fields = JSON.parse(Buffer.from(cursor, "base64url").toString("utf8"));
  } catch {
    return undefined;
  }
  const result = swap(fields);
  return moved ? Buffer.from(JSON.stringify(result)).toString("base64url") : undefined;
}

interface Refusal {
  route: string;
  kinds: readonly Scope["kind"][];
  status: number;
  code: string;
  reason: string;
}

const reviewedRefusals: readonly Refusal[] = [
  {
    route: `GET ${apiRoutes.changeEffectMerge}`,
    kinds: ["all", "project", "roots"],
    status: 404,
    code: "change_effect_merge_not_found",
    reason: "the sample store holds no merge receipt; the route reads the store before it refuses",
  },
  {
    route: `GET ${apiRoutes.experiment}`,
    kinds: ["all", "project", "roots"],
    status: 400,
    code: "experiment_scope",
    reason: "it reads only an experiment scope and refuses others before any data or store read",
  },
  {
    route: `GET ${apiRoutes.timelineMarkers}`,
    kinds: ["experiments"],
    status: 404,
    code: "markers_unavailable",
    reason: "an experiment has no issue markers; it refuses before any data read",
  },
];

interface Asked {
  route: string;
  form: Form;
  cell: string;
  page: "first" | "next" | "moved";
  status: number;
  code: string | null;
  read: boolean;
  declared: boolean;
  given: Record<string, string>;
  strict: boolean;
}

const address = (route: Route) => `${route.method ?? "GET"} ${route.path}`;
const takesCursor = (route: Route, required: boolean) =>
  route.parameters?.some(
    (parameter) => parameter.name === "cursor" && !!parameter.required === required
  ) === true;

let current: string | null = null;
let asks = 0;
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
const model = openModel(
  ":memory:",
  modules.flatMap(({ migrations }) => migrations ?? [])
);
const routes = registerSurfaces(modules, store).routes({
  model,
  sources: createSources({}, store),
});
const handle = createHandler(routes);
const byPath = new Map(routes.map((route) => [route.path, route]));
const formProblems: string[] = [];
const forms = selectionForms(formProblems);
const noSelection: Form = {
  name: "no selection field",
  query: "",
  selection: { scope: { kind: "all" }, window: { hours: 24 } },
  varied: true,
};

beforeAll(async () => {
  ({ id: generation } = await model.refresh(
    sources,
    { from, to, observedAt: to },
    new AbortController().signal,
    [...timelineRefresh(), ...overviewRefresh(store), ...experimentRefresh(store), pullsStep]
  ));
});
afterAll(() => model.close());

async function request(route: Route, form: Form, given: Record<string, string>) {
  const method = route.method ?? "GET";
  const query = new URLSearchParams(route.usesSelection === false ? "" : form.query);
  for (const [field, value] of Object.entries(given)) query.set(field, value);
  const key = String(asks++);
  current = key;
  try {
    const response = await handle(
      new Request(`http://localhost${route.path}?${query}`, {
        method,
        headers,
        body: method === "GET" ? undefined : JSON.stringify(beforeChangeCase),
      })
    );
    const body: unknown = await response.json();
    return { status: response.status, body, read: reads.has(key) };
  } finally {
    current = null;
  }
}

/** The selection forms a route accepts. */
const acceptedForms = (route: Route) =>
  route.usesSelection === false
    ? [noSelection]
    : forms.filter((form) => route.experiments || form.selection.scope.kind !== "experiments");
const kindOf = (form: Form) => form.selection.scope.kind;

/** A cursor a route answered for its own next page, in a form. */
interface Donor {
  form: Form;
  cursor: string;
}

/** A route's requests in some of its forms, the problems found, and the cursors it answered. */
interface Part {
  asked: Asked[];
  problems: string[];
  donors: Donor[];
}

/** Asks a request unless the same request was asked already (undefined then), into `asked`. */
function asker(asked: Asked[]) {
  const sent = new Set<string>();
  return async (
    target: Route,
    form: Form,
    cell: string,
    page: Asked["page"],
    given: Record<string, string>,
    strict: boolean
  ) => {
    const key = JSON.stringify([target.path, form.query, Object.entries(given).sort()]);
    if (sent.has(key)) return undefined;
    sent.add(key);
    const { status, body, read } = await request(target, form, given);
    asked.push({
      route: address(target),
      form,
      cell,
      page,
      status,
      code: errorSchema.safeParse(body).data?.error.code ?? null,
      read,
      declared: target.readsStore === true,
      given,
      strict,
    });
    return { status, body };
  };
}

/** Asks a route in each cell of the given forms, and the routes that continue its answers. */
async function askForms(route: Route, accepted: readonly Form[]): Promise<Part> {
  const problems: string[] = [];
  const asked: Asked[] = [];
  const donors: Donor[] = [];
  const ask = asker(asked);
  for (const form of accepted) {
    for (const cell of cellsFor(route, form, problems)) {
      const answer = await ask(route, form, cell.name, "first", cell.given, cell.strict);
      if (answer?.status !== 200) continue;
      const reached = new Set<string>();
      for (const next of nextPages(route.path, answer.body)) {
        const target = byPath.get(next.path);
        if (!target) {
          problems.push(
            `${route.path} answered a next cursor for ${next.path}, which no route serves`
          );
          continue;
        }
        if (target === route && next.fields.cursor)
          donors.push({ form, cursor: next.fields.cursor });
        // Each list's own next page, and each continuing route's every list in a varied form;
        // otherwise the first list each continuing route continues.
        if (
          target === route
            ? !cell.follow
            : reached.has(target.path) && !(cell.follow && form.varied)
        )
          continue;
        reached.add(target.path);
        const inherited = Object.fromEntries(
          Object.entries(cell.given).filter(([field]) =>
            target.parameters?.some(({ name }) => name === field)
          )
        );
        await ask(target, form, cell.name, "next", { ...inherited, ...next.fields }, true);
      }
    }
  }
  return { asked, problems, donors };
}

/**
 * A selection whose data cannot fill a page, such as one experiment on the Timeline, or whose
 * first page is a reviewed refusal, gets another selection's cursor moved to it: one of the same
 * scope kind, else the first the route answered in the order of its forms.
 */
async function askMoved(
  route: Route,
  accepted: readonly Form[],
  asked: Asked[],
  donors: readonly Donor[]
) {
  if (!takesCursor(route, false)) return;
  const ask = asker(asked);
  for (const form of accepted) {
    const own = asked.filter((entry) => entry.route === address(route) && entry.form === form);
    const base = own.find((entry) => entry.cell === everyParameter);
    if (!base || own.some((entry) => entry.page !== "first")) continue;
    const donor = donors.find((each) => kindOf(each.form) === kindOf(form)) ?? donors[0];
    const parse = (each: Form) =>
      selectionFrom(new URLSearchParams(each.query), route.parameters, route.fixedWindow);
    const moved = donor && moveCursor(donor.cursor, parse(donor.form), parse(form));
    if (moved)
      await ask(route, form, everyParameter, "moved", { ...base.given, cursor: moved }, true);
  }
}

function check(
  route: Route,
  accepted: readonly Form[],
  asked: readonly Asked[],
  problems: string[]
) {
  const name = address(route);
  const pages = continuations
    .filter(({ parents }) => parents.includes(route.path))
    .flatMap(({ page }) => byPath.get(page) ?? []);
  const reviewed = (entry: Asked) =>
    reviewedRefusals.find(
      (refusal) =>
        refusal.route === entry.route &&
        refusal.kinds.includes(entry.form.selection.scope.kind) &&
        refusal.status === entry.status &&
        refusal.code === entry.code
    );
  let refused = 0;
  for (const entry of asked) {
    // A next page names the list it continues, beside its cursor.
    const list = Object.entries(entry.given)
      .filter(([field]) => field !== "cursor" && samples[field] === fromAnswer)
      .map(([field, value]) => `, ${field}=${value}`)
      .join("");
    const where = `${entry.form.name}; ${entry.cell}; ${entry.page} page${list}`;
    if (entry.read && !entry.declared)
      problems.push(`${entry.route} reads the store and does not declare readsStore (${where})`);
    if (entry.status === 200 || reviewed(entry)) continue;
    if (!entry.strict && entry.status === 400) refused++;
    else
      problems.push(
        `${entry.route} (${where}) answered ${entry.status} ${entry.code}, which is no reviewed refusal`
      );
  }
  const served = accepted.filter((form) =>
    asked.some(
      (entry) =>
        entry.route === name &&
        entry.form === form &&
        entry.cell === everyParameter &&
        entry.status === 200
    )
  );
  for (const form of accepted) {
    const own = asked.filter((entry) => entry.route === name && entry.form === form);
    const base = own.find((entry) => entry.cell === everyParameter);
    if (!base) problems.push(`${name} was never asked in the ${form.name} selection`);
    // The self-check of next pages: a route that takes a cursor is asked on a next page in each
    // selection it accepts, also where its first page is a reviewed refusal.
    else if (
      takesCursor(route, false) &&
      (base.status === 200 || reviewed(base)) &&
      !own.some((entry) => entry.page !== "first" && (entry.status === 200 || reviewed(entry)))
    )
      problems.push(
        `${name} takes a cursor and was never asked on a next page in the ${form.name} selection`
      );
  }
  for (const target of [route, ...pages]) {
    const own = asked.filter((entry) => entry.route === address(target));
    for (const { name: field, required } of target.parameters ?? []) {
      if (!own.some((entry) => field in entry.given))
        problems.push(`${address(target)} declares ${field} and no request sent it`);
      if (!required && !own.some((entry) => !(field in entry.given)))
        problems.push(`${address(target)} declares ${field} as optional and every request sent it`);
    }
    if (target.readsStore && !own.some((entry) => entry.read))
      problems.push(`${address(target)} declares readsStore and read no store`);
    for (const refusal of reviewedRefusals)
      if (refusal.route === address(target) && !own.some((entry) => reviewed(entry) === refusal))
        problems.push(`${refusal.route} no longer answers ${refusal.status} ${refusal.code}`);
  }
  const answered = (target: Route, form: Form, field: string, value: string) =>
    asked.some(
      (entry) =>
        entry.route === address(target) &&
        entry.form === form &&
        entry.given[field] === value &&
        entry.status === 200
    );
  for (const form of served) {
    for (const { name: field } of route.parameters ?? []) {
      const sample = samples[field];
      const values = sample === undefined || sample === fromAnswer ? [] : sample(form);
      if (form.varied && values.length > 1)
        for (const value of values)
          if (!answered(route, form, field, value))
            problems.push(`${name} never answered ${field}=${value} in the ${form.name} selection`);
    }
    for (const page of pages) {
      if (!page.experiments && form.selection.scope.kind === "experiments") continue;
      if (
        !asked.some(
          (entry) => entry.route === address(page) && entry.form === form && entry.status === 200
        )
      )
        problems.push(
          `${address(page)} was never asked in the ${form.name} selection, after ${name}`
        );
      for (const { name: field } of page.parameters ?? [])
        for (const value of form.varied ? (answeredValues[field] ?? []) : [])
          if (!answered(page, form, field, value))
            problems.push(
              `${address(page)} never answered ${field}=${value} in the ${form.name} selection, after ${name}`
            );
    }
  }
  if (problems.length > 0) {
    const count = (page: Asked["page"]) => asked.filter((entry) => entry.page === page).length;
    problems.push(
      `report: ${asked.length} requests in ${accepted.length} selection forms; ${count("next")} next pages from answers, ${count("moved")} with a moved cursor; ${route.usesSelection === false ? 0 : forms.length - accepted.length} experiment selection forms the router refuses, not asked; ${refused} cells the route refused with 400`
    );
  }
}

test("each route whose cursor is required continues another route's answer", () => {
  const pages = new Set(continuations.map(({ page }) => page));
  expect(
    routes.filter((route) => takesCursor(route, true) && !pages.has(route.path)).map(address)
  ).toEqual([]);
  expect(
    continuations
      .flatMap(({ parents, page }) => [...parents, page])
      .filter((path) => !byPath.has(path))
  ).toEqual([]);
});

// Each route is asked in one row for each group of its selection forms: a scope kind, and for a
// kind whose scope lists keys, one count of them, so no row holds two of the forms that vary every
// parameter. One row for all of a route's requests, and then one row for each scope kind, took more
// than half of the row's guard on a loaded machine. Its last row asks the moved next pages and
// checks all the answers together. A group's requests run once; the last row asks a group that no
// earlier row asked, such as when it runs alone, one group after another, because `request` tells
// reads apart by one `current`.
function groupOf({ selection: { scope } }: Form): string {
  const keys = scope.kind === "roots" ? scope.roots : scope.kind === "experiments" ? scope.ids : [];
  return keys.length === 0
    ? `${scope.kind} selection forms`
    : `${scope.kind} selection forms of ${keys.length} ${keys.length === 1 ? "key" : "keys"}`;
}

const parts = new Map<string, Promise<Part>>();
function askGroup(route: Route, group: string) {
  const key = `${address(route)}\0${group}`;
  let part = parts.get(key);
  if (part === undefined) {
    part = askForms(
      route,
      acceptedForms(route).filter((form) => groupOf(form) === group)
    );
    parts.set(key, part);
  }
  return part;
}

for (const route of routes.filter((each) => !takesCursor(each, true))) {
  const groups = [...new Set(acceptedForms(route).map(groupOf))];
  for (const group of groups)
    test(`${address(route)} is asked in each cell of its ${group}`, async () => {
      expect((await askGroup(route, group)).asked.length).toBeGreaterThan(0);
    });
  test(`${address(route)} declares readsStore exactly when a request in some cell the router accepts reads the transcript store; each answer is 200 or a reviewed refusal, as a refusal before a store read hides that read, or a 400 for a parameter left out or out of its scope kind`, async () => {
    const accepted = acceptedForms(route);
    const asked: Asked[] = [];
    const donors: Donor[] = [];
    const problems = [...formProblems];
    for (const group of groups) {
      const part = await askGroup(route, group);
      asked.push(...part.asked);
      donors.push(...part.donors);
      problems.push(...part.problems);
    }
    const order = (donor: Donor) => accepted.indexOf(donor.form);
    await askMoved(
      route,
      accepted,
      asked,
      donors.sort((a, b) => order(a) - order(b))
    );
    check(route, accepted, asked, problems);
    expect([...new Set(problems)]).toEqual([]);
  });
}
