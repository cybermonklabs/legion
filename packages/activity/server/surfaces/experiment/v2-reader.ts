import type { Database } from "bun:sqlite";
import {
  experimentLabelKey,
  replicaStatusUnavailable,
  type Selection,
  sessionInvalidationsUnavailable,
  sessionInvalidationTable,
  sessionsBeingAddedSource,
  spanMembershipSource,
} from "../../../shared/contract";
import { labelExperimentId } from "../../../shared/experiment-label";
import { nanosPerMs } from "../../../shared/experiment-window";
import { type TimeParts, timePartOf } from "../../../shared/timeline";
import { type ComparisonDurationsNs, reasonText } from "../../compare/method";
import { HttpError } from "../../http";
import {
  type MembershipCoverageRow,
  membershipProved,
  membershipSources,
} from "../../membership-coverage";
import {
  type HeldReason,
  heldSessionsDetail,
  type ReadModel,
  sessionRowsDetail,
} from "../../model";
import { uncheckedSurfaceHistory } from "../../model/replica-recovery";
import { sessionSpans } from "../../model/session-spans";
import { msText } from "../../model/time-ns";
import { waitMembers } from "../../model/time-split";
import type { WorkNs } from "../../model/work-sums";
import { ProblemError } from "../../problem";
import { type Bindings, experimentScopeSql, iso, workNotMeasuredSql } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { ExactWindow } from "../../v2-query";
import { modelCallRowsSql, type Scope, toolRowsSql } from "./call-window";
import { type Experiment, type ExperimentList, toolDaySource } from "./contract";
import { time } from "./merges";
import {
  labelTieInWindowSql,
  labelTieLegionSql,
  otherSessionPeriods,
  readExperimentList,
  readExperimentWithCost,
  type SessionReads,
  sessionCostReason,
  sessionWorkReason,
} from "./read";
import { readExperimentRecord } from "./record";
import { hourMs } from "./storage";
import {
  readStoredSplits,
  type SplitMembers,
  type StoredSplit,
  summedMembers,
} from "./time-split-store";
import { itemGrades } from "./v2-grades";
import { itemIssueSamples } from "./v2-issues";
import type {
  CallFacts,
  ItemFacts,
  Notices,
  RoleFacts,
  SessionFacts,
  SplitFacts,
  ToolFacts,
} from "./v2-item";
import { exactMs, type Known, type Ms, partNames, publishedHours, windowText } from "./v2-item";
import { proveSavedTools, savedToolCuts, type ToolProof, verifiedToolsOf } from "./v2-tool-cuts";
import { type ExperimentRead, type ExperimentSelection, withExperimentSelection } from "./window";

/*
 * Every read of the read model that the v2 experiment routes make. The item's numbers come from
 * the experiment reader (`readExperiment`), and what that reader does not give per
 * session (its span, published hours, open time, tool starts and call counts) from this file's own
 * queries over the same selection, in the same transaction.
 */

/**
 * Refuses a project key that the data set holds no evidence of. Dispatch's own project visibility
 * is a label route's access check (API design, "The experiment read"); here the store's is: the
 * projects whose Dispatch rows the store showed at the generation's reads (`visible_projects`,
 * each with a public issue life, whatever the window), and the projects of the kept issues, which
 * a writer from before that table leaves as the only evidence. A project with no issue in the
 * window is therefore still found.
 */
function requireProject(db: Database, project: string) {
  const found = db
    .query<{ found: 1 }, [string]>(
      `SELECT 1 AS found FROM visible_projects WHERE project = ?1
       UNION ALL SELECT 1 FROM issues WHERE project = ?1 LIMIT 1`
    )
    .get(project);
  if (found === null)
    throw new ProblemError("PROJECT_NOT_FOUND", `No project has the key ${project}.`);
}

/**
 * Reads `selection` with `read`; for a window wholly outside the read model, answers `uncovered`
 * with the reader's own coverage text instead. The selection refuses that window with 416
 * `window_unavailable`, which has no v2 code, and these routes answer it at 200 with reasons, as
 * Dispatch does (API design v80, "The collection's answer"). The refusal comes after the selection
 * found a data set, so a model with none still refuses with MODEL_BUILDING or MODEL_UNAVAILABLE
 * before `uncovered` reads a row of it.
 */
function withCoveredSelection<T>(
  model: ReadModel,
  selection: ExperimentSelection,
  read: (read: ExperimentRead) => T,
  uncovered: (coverage: string) => T
): T {
  try {
    return withExperimentSelection(model, selection, read);
  } catch (error) {
    if (!(error instanceof HttpError && error.code === "window_unavailable")) throw error;
    return model.db.transaction(() => uncovered(error.message))();
  }
}

/**
 * The window that a read admitted: the requested exact bounds, clipped to the read model's span as
 * the selection clips them. The answer's numbers cover this window, so its `window` member names it
 * (API design: "the exact admitted window").
 */
function admittedWindow(requested: ExactWindow, read: ExperimentRead): ExactWindow {
  const first = BigInt(read.from) * nanosPerMs;
  const last = BigInt(read.to) * nanosPerMs;
  const fromNs = requested.fromNs > first ? requested.fromNs : first;
  const toNs = requested.toNs < last ? requested.toNs : last;
  return { fromNs, toNs, from: Number(fromNs / nanosPerMs), to: Number(toNs / nanosPerMs) };
}

/**
 * The collection's own answer: the reader's page of labels, and why the total is not known. A
 * window outside the read model and membership records the store does not show complete are the
 * collection's own gaps; the other two reasons are the reader's, with its own detail.
 */
export interface CollectionFacts {
  items: ExperimentList["items"];
  total: number | null;
  total_unknown: {
    reason:
      | "unverified_candidate"
      | "membership_refused"
      | "window_not_covered"
      | "membership_not_proved";
    detail: string;
  } | null;
  limit: number;
  offset: number;
  window: ExactWindow;
}

/**
 * The project's labels from the experiment reader (`readExperimentList`), as collection items. The
 * reader lists a project's experiments under the label that selects each one again and gives each
 * label's session count, its own reason for a count it cannot give, and its own `total_unknown`.
 * All of those pass through as they came: a parity driver compares the two servers' texts, and the
 * reader's own sentence is the one the page shows. The collection adds the one gap the reader
 * cannot see, a window the read model covers only in part or not at all, and keeps the refusal of
 * a data set without a membership read.
 *
 * The reader lists every label the data set holds. A label with no session in the window, which
 * the reader counts 0, keeps that 0 once membership is proved, as its item does: no record of a
 * session is then missing, and a notice that could leave one out already nulls every count, with
 * its words. Before that, the membership reason replaces it. This read model knows a label only by
 * the writer's rows, which it keeps for a label with a tie in the data set's window; a label with
 * no tie there is unknown, and its item is NOT_FOUND too. A stored label whose ID breaks
 * the launcher's rule names no experiment, so the reader leaves it out, and the list is complete
 * without it.
 */
export function readCollectionFromExperimentReader(
  model: ReadModel,
  project: string,
  window: ExactWindow,
  page: { limit: number; offset: number }
): CollectionFacts {
  return withCoveredSelection(
    model,
    { scope: { kind: "project", project }, window: windowText(window) },
    (read): CollectionFacts => {
      requireProject(model.db, project);
      const admitted = admittedWindow(window, read);
      // While a label could be missing or undercounted, no count orders the list.
      const proved = experimentMembershipProved(model.db, admitted);
      let list: ExperimentList;
      try {
        list = readExperimentList(model.db, read, page, proved ? "sessions" : "label");
      } catch (error) {
        if (!(error instanceof HttpError && error.code === "source_unavailable")) throw error;
        return {
          items: [],
          total: null,
          total_unknown: { reason: "membership_refused" as const, detail: error.message },
          ...page,
          window: admitted,
        };
      }
      // A window the model covers only in part may hold experiments the model does not: the total
      // is not known, and the selection's own words name the span it read.
      let totalUnknown: CollectionFacts["total_unknown"] = list.total_unknown;
      if (
        totalUnknown === null &&
        (admitted.fromNs !== window.fromNs || admitted.toNs !== window.toNs)
      ) {
        const detail = read.receipt.coverage.find(({ source }) => source === "read model")?.detail;
        if (detail == null) throw new Error("A clipped selection names no available window.");
        totalUnknown = { reason: "window_not_covered", detail };
      }
      if (totalUnknown === null && !proved)
        totalUnknown = { reason: "membership_not_proved", detail: membershipUnproved };
      // The reader names each row by the value that selects it again, which for a project is the
      // label's whole key; the collection sends that key's label and its experiment ID. Every
      // other count and every reason comes through as the reader wrote it.
      const prefix = experimentLabelKey(project, "");
      return {
        items: list.items.map(({ experiment, sessions, sessions_unknown }) => {
          const label = experiment.slice(prefix.length);
          const id = labelExperimentId(label);
          if (id === null) throw new Error(`The list reader gave ${experiment}, no experiment.`);
          // Each count could miss a session the store has not shown as a member. A count of none
          // claims that no session is in the window, so the membership reason replaces it too.
          if (!proved)
            return {
              label,
              experiment: id,
              sessions: null,
              sessions_unknown:
                sessions === null && sessions_unknown !== null
                  ? sessions_unknown
                  : membershipUnproved,
            };
          return { label, experiment: id, sessions, sessions_unknown };
        }),
        total: totalUnknown === null ? list.total : null,
        total_unknown: totalUnknown,
        limit: list.limit,
        offset: list.offset,
        window: admitted,
      };
    },
    // Nothing of the window is admitted, so the answer names the window the caller asked for.
    (coverage): CollectionFacts => {
      requireProject(model.db, project);
      return {
        items: [],
        total: null,
        total_unknown: { reason: "window_not_covered" as const, detail: coverage },
        ...page,
        window,
      };
    }
  );
}

// The design's reasons for the members whose pipeline facts do not exist yet (API design, "The
// item's answer"), sent as the design words them so that the parity driver can match them.
const netModelReason = "session hours give no model time net of failed requests";
const toolWorkReason = "session hours give no tool work by class";
// A session with no kept time split keeps the design's reasons for what only the split gives.
const designMembers: SplitMembers = {
  modelWork: { ns: null, reason: netModelReason },
  failedInModel: { ns: null, reason: netModelReason },
  toolWork: { byClass: null, reason: toolWorkReason },
};
const causeReason = "the time split's causes are not read by this server yet";
// The time split decides each wait cause after its check for a refused call, which the store's lost time
// feeds, and gives a person wait from the open asks (`decide` in `model/time-split.ts`). A record of
// either that the store has not loaded moves time from one cause to another, and the store does not
// publish whether the Dispatch and Legion lanes are complete (`sources/index.ts`, `dispatch`), so
// until it does no cause is sent, not even as 0.
const lanesUnready = {
  ns: null,
  reason:
    "the store does not yet show whether its records of asks to people and of lost time are complete, and a missing record would move time from one wait cause to another",
} as const;
const laneFed: ReadonlySet<string> = new Set(waitMembers);
// A label's tie whose session has no published hour in the window: its span, clipped to the tie,
// meets no hour of the window, or it has no span. Its hours, calls and every figure of its hours
// are unknown (API design: "A tied session with no publication has null `hours`", and "A tied
// session with no published hours has unknown call counts").
const noHourReason = "no hour of this session in the window is published in this data set";
const noHourRead = "the read used no published session hour of the window";
// TELEM's lost-time rules (C6 v3): time is a label's only where every issue that holds the session
// then is proved to be in the project, and the answer names nothing of the others.
const sharedTimeReason = "time also tied to an issue not proved to be in the project is left out";

const readerParts: Partial<Record<(typeof partNames)[number], keyof TimeParts>> = {
  work: "work",
  waiting: "waiting",
  stalled: "stalled",
  interrupted: "interrupted",
  outside_classifier: "outsideClassifier",
  residual_gap: "residualGap",
  unknown: "unknown",
};

type PartsNs = Record<keyof TimeParts, bigint>;
const zeroParts = (): PartsNs => ({
  work: 0n,
  waiting: 0n,
  stalled: 0n,
  interrupted: 0n,
  outsideClassifier: 0n,
  residualGap: 0n,
  unknown: 0n,
});

/** `workTimeParts` in integer nanoseconds: null when no work is recorded. */
function partsOfRows(rows: readonly WorkNs[]): PartsNs | null {
  if (rows.length === 0) return null;
  const parts = zeroParts();
  for (const { state, classifier, ns } of rows) parts[timePartOf(state, classifier)] += ns;
  return parts;
}

const statesOf = (states: ReadonlyMap<string, bigint>) =>
  Object.fromEntries([...states].map(([state, ns]) => [state, exactMs(ns)]));

/**
 * One session of the seam: its answer row, and the integer nanoseconds that its role and the
 * total add up exactly (the reader rounds its own sums to the millisecond).
 */
interface SeamSession {
  facts: SessionFacts;
  /** Null when no work is recorded, or when the session's work is not known. */
  parts: PartsNs | null;
  workUnknown: boolean;
  statesNs: ReadonlyMap<string, bigint>;
  toolRows: readonly ToolRow[] | null;
  openNs: bigint | null;
  /** What the time split gives the session in the window, or why it gives nothing. */
  split: SplitMembers;
  /** Why the model could not establish the session's rows at the cut, in its own words. */
  cut: string | undefined;
  /**
   * A tie with no published hour in the window, which the reader's population leaves out, so the
   * seam counts it, and whether its work is not measured; null for a session the reader counts.
   */
  unpublished: { unmeasured: boolean } | null;
}

/** The parts of `sessions` added in nanoseconds; null wherever `summedSplit` gives no parts. */
function summedNs(sessions: readonly SeamSession[], readerParts: TimeParts | null): PartsNs | null {
  if (readerParts === null || sessions.some(({ workUnknown }) => workUnknown)) return null;
  const sum = zeroParts();
  for (const { parts } of sessions)
    if (parts !== null)
      for (const part of Object.keys(sum) as (keyof TimeParts)[]) sum[part] += parts[part];
  return sum;
}

/**
 * The split of `sessions` added in nanoseconds. It is null with the reader's reason where the
 * reader's own sum is null, or with a session's reason where one session's work is not known.
 */
function summedSplit(
  sessions: readonly SeamSession[],
  readerParts: TimeParts | null,
  readerReason: string | null
): SplitFacts {
  const sum = summedNs(sessions, readerParts);
  if (sum !== null) return splitOf(sum, null, summedMembers(sessions.map(({ split }) => split)));
  const unknown = sessions.find((session) => session.workUnknown);
  return splitOf(
    null,
    readerReason ?? unknown?.facts.parts_unknown.find(({ part }) => part === "work")?.reason ?? null
  );
}

/**
 * The answer's parts of `sum` and of `members`, keyed as the answer names them: exactly the parts
 * `splitOf` gives a number for, since a part the answer does not give has no count to carry.
 */
function partsNsOf(sum: PartsNs, members: SplitMembers): ReadonlyMap<string, bigint> {
  const parts = new Map<string, bigint>(
    Object.entries(readerParts).flatMap(([part, own]) =>
      own === undefined ? [] : [[part, sum[own]] as const]
    )
  );
  if (members.modelWork.ns !== null) parts.set("model_work", members.modelWork.ns);
  if (members.failedInModel.ns !== null)
    parts.set("failed_request_in_model", members.failedInModel.ns);
  return parts;
}

function summedStates(sessions: readonly SeamSession[]) {
  const states = new Map<string, bigint>();
  for (const session of sessions)
    for (const [state, ns] of session.statesNs) states.set(state, (states.get(state) ?? 0n) + ns);
  return statesOf(states);
}

/**
 * The cut note of each session of `sessions`, as the model words it (`readSessionCutCoverage`
 * gives one session the same text). A note says that the refresh could not establish the session's
 * rows at the cut, which the work gaps do not say: the hours it published are not the session's
 * hours, so the item sends no hour count for it and names every part the hours feed.
 */
function readCutNotes(
  db: Database,
  generation: string,
  sessions: string,
  window: { from: number; to: number }
): Map<string, string> {
  const notes = new Map<string, string>();
  if (db.query("SELECT 1 FROM sqlite_schema WHERE name = 'session_cut_notes'").get() === null)
    return notes;
  const rows = db
    .query<
      {
        host: string;
        sessionId: string;
        state: string;
        reason: string;
        dataAt: number | null;
      },
      Bindings
    >(
      `SELECT host, session_id AS sessionId, state, reason, data_at AS dataAt
       FROM session_cut_notes
       WHERE generation_id = $generation
         AND (host, session_id) IN (SELECT host, session_id FROM ${sessions})`
    )
    .all({ generation, from: window.from, to: window.to });
  for (const { host, sessionId, state, reason, dataAt } of rows)
    notes.set(
      sessionKey(host, sessionId),
      state === "held"
        ? heldSessionsDetail(host, 1, dataAt ?? 0, reason as HeldReason)
        : sessionRowsDetail(reason as Parameters<typeof sessionRowsDetail>[0], host, [sessionId])
    );
  return notes;
}

/**
 * The reader's seven parts as the 20 of the answer, with the time split's model work and failed requests in
 * model from `members`; a part neither gives is null.
 */
function splitOf(
  parts: PartsNs | null,
  reason: string | null,
  members: SplitMembers = designMembers
): SplitFacts {
  const split = { parts: {}, parts_unknown: [], parts_may_include: [] } as unknown as SplitFacts;
  const fromSplit = {
    model_work: members.modelWork,
    failed_request_in_model: members.failedInModel,
  };
  for (const part of partNames) {
    const own = readerParts[part];
    const time = laneFed.has(part)
      ? lanesUnready
      : part === "model_work" || part === "failed_request_in_model"
        ? fromSplit[part]
        : null;
    const ns = parts === null ? null : own !== undefined ? parts[own] : (time?.ns ?? null);
    (split.parts as Record<string, Ms | null>)[part] = ns === null ? null : exactMs(ns);
    if (ns === null)
      split.parts_unknown.push({
        part,
        reason:
          parts === null
            ? (reason ?? "no work of these sessions is recorded")
            : (time?.reason ?? causeReason),
      });
  }
  return split;
}

const unknownSplit = (reason: string): SplitMembers => ({
  modelWork: { ns: null, reason },
  failedInModel: { ns: null, reason },
  toolWork: { byClass: null, reason },
});

/**
 * What the kept time split gives a session whose hours give `parts` and `statesNs`. The split and the
 * hours read one R6 set over the same periods, so where they disagree on the work or on R6
 * `model` time one of them read another set or another span, and the split's numbers would break
 * the design's sums ("`model_work + failed_request_in_model = states.model`", and the tools'
 * `work_ms` "add up to `work − model_work − failed_request_in_model`"); they are not sent.
 */
function guardedSplit(
  stored: StoredSplit | undefined,
  parts: PartsNs,
  statesNs: ReadonlyMap<string, bigint>,
  toolRows: readonly ToolRow[] | null
): SplitMembers {
  if (stored === undefined) return designMembers;
  if ("unread" in stored) return unknownSplit(stored.unread);
  const { workNs, modelWork, failedInModel, toolWork } = stored;
  const modelNs = statesNs.get("model") ?? 0n;
  const splitModelNs =
    modelWork.ns !== null && failedInModel.ns !== null ? modelWork.ns + failedInModel.ns : null;
  const differs =
    workNs !== parts.work
      ? `the time split gives ${msText(workNs)} ms of work where the session hours give ${msText(parts.work)} ms`
      : splitModelNs !== null && splitModelNs !== modelNs
        ? `the time split gives ${msText(splitModelNs)} ms of model work and failed requests in model where the session hours give ${msText(modelNs)} ms of R6 model time`
        : null;
  // A member the split already leaves unknown keeps the split's own reason.
  if (differs !== null)
    return {
      modelWork: modelWork.ns === null ? modelWork : { ns: null, reason: differs },
      failedInModel: failedInModel.ns === null ? failedInModel : { ns: null, reason: differs },
      toolWork: toolWork.byClass === null ? toolWork : { byClass: null, reason: differs },
    };
  const listed = new Set(toolRows?.map((row) => row.class));
  const unlisted =
    toolRows === null || toolWork.byClass === null
      ? undefined
      : [...toolWork.byClass].find(([name, ns]) => ns > 0n && !listed.has(name))?.[0];
  if (unlisted === undefined) return stored;
  return {
    modelWork,
    failedInModel,
    toolWork: {
      byClass: null,
      reason: `the time split gives tool work to the class ${unlisted}, which the session's tool list does not hold`,
    },
  };
}

/**
 * `split` with each part it gives named in `parts_may_include`, under `reason`: the part holds a
 * number, and that number may hold hours the reason says are not established. A part that is
 * already null keeps the reason it has, since the schema admits no known part in `parts_unknown`
 * and no null part in `parts_may_include`.
 */
function mayInclude(split: SplitFacts, reason: string | undefined): SplitFacts {
  if (reason === undefined) return split;
  return {
    ...split,
    parts_may_include: [
      ...split.parts_may_include,
      ...Object.entries(split.parts)
        .filter(([, ms]) => ms !== null)
        .map(([part]) => ({ part, reason })),
    ] as SplitFacts["parts_may_include"],
  };
}

const known = (value: number | null, reason: string | null | undefined): Known =>
  value === null ? { value: null, reason: reason ?? "not known" } : { value, reason: null };

/** A class's tool time in integer nanoseconds, and its starts. */
type ToolRow = { class: string; ns: bigint; starts: number };

/**
 * The tool list of `rows`, or no list when `rows` is null; `unknown` is why the list misses the
 * calls of some sessions or of all (API design: "`tools_unknown` is null or the reason that the
 * list does not hold the tool calls of some sessions"). Each listed class's `work_ms` is its
 * share of the time split's tool work, `work`; a listed class that the split gives no share has 0.
 */
function toolList(
  rows: readonly ToolRow[] | null,
  unknown: string | null,
  work: SplitMembers["toolWork"] = designMembers.toolWork
): ToolFacts {
  if (rows === null) return { tools: [], tools_unknown: unknown, tools_work_unknown: null };
  const byClass = new Map<string, { ns: bigint; starts: number }>();
  for (const row of rows) {
    const sum = byClass.get(row.class) ?? { ns: 0n, starts: 0 };
    sum.ns += row.ns;
    sum.starts += row.starts;
    byClass.set(row.class, sum);
  }
  const tools = [...byClass]
    .sort(([a, x], [b, y]) => (y.ns > x.ns ? 1 : y.ns < x.ns ? -1 : a < b ? -1 : 1))
    .map(([name, { ns, starts }]) => ({
      class: name,
      ms: exactMs(ns),
      work_ms: work.byClass === null ? null : exactMs(work.byClass.get(name) ?? 0n),
      starts,
    }));
  return {
    tools,
    tools_unknown: unknown,
    tools_work_unknown: work.byClass === null && tools.length > 0 ? work.reason : null,
  };
}

/** The tool list of `sessions` together; it misses the calls of a session that has no list. */
function summedTools(sessions: readonly SeamSession[], callsReason: string | null): ToolFacts {
  if (callsReason !== null) return toolList(null, callsReason);
  const missing = sessions.find(({ toolRows }) => toolRows === null);
  return toolList(
    sessions.flatMap(({ toolRows }) => toolRows ?? []),
    missing?.facts.tools_unknown ?? null,
    summedMembers(sessions.map(({ split }) => split)).toolWork
  );
}

/**
 * The cut notes of `sessions`, each once, as one reason (`reasonText`: each note is a whole
 * sentence, so the next follows it after a space); undefined when none has one.
 */
function cutOf(sessions: readonly SeamSession[]): string | undefined {
  const notes = [...new Set(sessions.flatMap(({ cut }) => cut ?? []))];
  return notes.length === 0 ? undefined : reasonText(notes);
}

type MemberRow = {
  host: string;
  sessionId: string;
  role: string;
  issueKey: string | null;
  fromAt: number;
  toAt: number | null;
  spanFrom: number | null;
  spanTo: number | null;
};

const sessionKey = (host: string, sessionId: string) => `${host}\u0000${sessionId}`;

/** The nanoseconds of [a, b) inside [lo, hi). */
const overlapNs = (a: bigint, b: bigint, lo: bigint, hi: bigint) => {
  const from = a > lo ? a : lo;
  const to = b < hi ? b : hi;
  return to > from ? to - from : 0n;
};

/**
 * Each session of the selection with what the reader does not give per session: its role and
 * issue as the reader takes them, its span, the UTC hours its span touches inside its belonging
 * periods (the data set's published hour rows), its open time in the window, its work by R6
 * state, its tool time and starts by class, its model calls and its cost. The work, its gaps, the
 * tool time, the cost and the missing calls come from the reader's own read of them (`reads`), so
 * each source is read once.
 */
function readSessions(
  db: Database,
  read: ExperimentRead,
  experiment: string,
  item: Experiment,
  reads: SessionReads,
  window: ExactWindow
): SeamSession[] {
  const generation = read.receipt.generation;
  const { bindings } = experimentScopeSql(
    db,
    generation,
    { kind: "experiments", ids: [experiment] },
    read.from,
    read.to
  );
  const trims = read.trims ?? { fromTrimNs: 0, toTrimNs: 0 };
  const callBindings: Bindings = { ...bindings, ...trims };
  const spans = sessionSpans(db, generation);
  // The sessions of this read, with their Legion role and issue, as `readExperimentWithCost`
  // built them on this connection for a window holding this one. Deriving them again here cost
  // more than every other statement of the read together.
  const sessions = `(SELECT * FROM temp.experiment_read_sessions
    WHERE from_at < $to AND to_at > $from)`;
  const ids = `WITH ids AS (
      SELECT host, session_id, min(role) AS role FROM ${sessions} GROUP BY host, session_id
    )`;
  // A label's session counts its calls only inside its periods; a launch's, over the window.
  const labelPeriods =
    read.receipt.scope.kind === "label"
      ? `SELECT DISTINCT host, session_id, from_at, to_at FROM ${sessions}`
      : undefined;
  const callScope: Scope = labelPeriods === undefined ? "ids" : { periods: labelPeriods };
  const rows = db
    .query<MemberRow, Bindings>(
      `SELECT e.host, e.session_id AS sessionId, e.role, e.issue_key AS issueKey,
         e.from_at AS fromAt, e.to_at AS toAt, s.from_at AS spanFrom, s.to_at AS spanTo
       FROM ${sessions} e LEFT JOIN ${spans} s USING (host, session_id)
       ORDER BY e.host, e.session_id, e.from_at`
    )
    .all({ from: read.from, to: read.to });
  // A label's sessions whose time in the window is also tied to an issue not proved to be in the
  // project there; one with no other time in the window has no row above and still counts.
  const shared = new Map<string, Omit<MemberRow, "fromAt" | "toAt">>();
  for (const row of db
    .query<Omit<MemberRow, "fromAt" | "toAt">, Bindings>(
      `SELECT e.host, e.session_id AS sessionId, min(e.role) AS role, min(e.issue_key) AS issueKey,
         s.from_at AS spanFrom, s.to_at AS spanTo
       FROM temp.experiment_read_shared e LEFT JOIN ${spans} s USING (host, session_id)
       WHERE e.from_at < $to AND e.to_at > $from GROUP BY e.host, e.session_id`
    )
    .all({ from: read.from, to: read.to }))
    shared.set(sessionKey(row.host, row.sessionId), row);

  const { workCurrent, work, workGaps } = reads;
  const cutNotes = readCutNotes(db, generation, sessions, read);

  const callsReason = item.tools.state === "costed" ? null : item.tools.reason;
  const tools = reads.tools ?? new Map<string, ToolRow[]>();
  const costs = new Map<
    string,
    { usd: number; unpriced: number; negative: number; calls: number }
  >();
  if (callsReason === null) {
    for (const [key, { usd, unpriced, negative }] of reads.costs)
      costs.set(key, { usd, unpriced, negative, calls: 0 });
    for (const row of db
      .query<{ host: string; sessionId: string; calls: number }, Bindings>(
        `${ids} SELECT host, session_id AS sessionId, sum(calls) AS calls
         FROM (${modelCallRowsSql(callScope)}) GROUP BY host, session_id`
      )
      .all(callBindings)) {
      const cost = costs.get(sessionKey(row.host, row.sessionId));
      if (cost) cost.calls = row.calls;
      else
        costs.set(sessionKey(row.host, row.sessionId), {
          usd: 0,
          unpriced: 0,
          negative: 0,
          calls: row.calls,
        });
    }
  }

  const bySession = new Map<string, MemberRow[]>();
  for (const row of rows) {
    const list = bySession.get(sessionKey(row.host, row.sessionId)) ?? [];
    list.push(row);
    bySession.set(sessionKey(row.host, row.sessionId), list);
  }
  const nsPerMs = 1_000_000n;
  const fromHour = Math.floor(window.from / hourMs) * hourMs;
  // One read of the kept time split for all the sessions, each cut to its periods in the window.
  const splits = readStoredSplits(
    db,
    [...bySession.values()].map((periods) => ({
      host: periods[0]?.host ?? "",
      sessionId: periods[0]?.sessionId ?? "",
      periods: periods.map(({ fromAt, toAt }) => {
        const from = BigInt(fromAt) * nsPerMs;
        const to = toAt === null ? window.toNs : BigInt(toAt) * nsPerMs;
        return {
          fromNs: from > window.fromNs ? from : window.fromNs,
          toNs: to < window.toNs ? to : window.toNs,
        };
      }),
    }))
  );
  const published = [...bySession].map(([key, periods]): SeamSession => {
    const [first] = periods as [MemberRow, ...MemberRow[]];
    const spanned = first.spanFrom !== null && first.spanTo !== null;
    const hourRows = new Set<number>();
    let openNs = 0n;
    if (first.spanFrom !== null && first.spanTo !== null)
      for (const period of periods) {
        const lo = Math.max(first.spanFrom, period.fromAt);
        const hi = Math.min(first.spanTo, period.toAt ?? first.spanTo);
        for (
          let hour = Math.max(Math.floor(lo / hourMs) * hourMs, fromHour);
          hour < hi;
          hour += hourMs
        ) {
          if (hour > window.to) break;
          hourRows.add(hour);
        }
        openNs += overlapNs(BigInt(lo) * nsPerMs, BigInt(hi) * nsPerMs, window.fromNs, window.toNs);
      }
    const gaps = workGaps.get(key);
    const workRows = work.get(key) ?? [];
    const workUnknown = !workCurrent || gaps !== undefined;
    const parts = workUnknown ? null : partsOfRows(workRows);
    const partsReason = !workCurrent
      ? "work sums are unavailable for this read model generation"
      : gaps !== undefined
        ? sessionWorkReason(gaps)
        : "no work of this session is recorded";
    const statesNs = new Map<string, bigint>();
    if (parts !== null)
      for (const { state, ns } of workRows) statesNs.set(state, (statesNs.get(state) ?? 0n) + ns);
    const toolRows = callsReason === null ? (tools.get(key) ?? []) : null;
    const split = workUnknown
      ? unknownSplit(partsReason)
      : guardedSplit(splits.get(key), parts ?? zeroParts(), statesNs, toolRows);
    const cost = costs.get(key);
    const { gap, words } = reads.callGaps.get(key) ?? {};
    const costReason =
      callsReason ??
      sessionCostReason(
        {
          negative: cost?.negative ?? 0,
          unpriced: cost?.unpriced ?? 0,
          ...(gap === undefined ? {} : { [gap]: 1 }),
        },
        words === undefined ? [] : [words]
      );
    const cut = cutNotes.get(key);
    // A session's calls are figures of its hours (API design: each session-hour row gives
    // `model_calls` and `unpriced`), so a cut that leaves its hours unknown leaves them unknown.
    const calls: CallFacts =
      callsReason !== null
        ? { reason: callsReason }
        : cut !== undefined
          ? { reason: cut }
          : { model_calls: cost?.calls ?? 0, unpriced: cost?.unpriced ?? 0, reason: null };
    const facts: SessionFacts = {
      host: first.host,
      session_id: first.sessionId,
      role: first.role,
      issue_key: first.issueKey,
      started_at: iso(first.spanFrom ?? first.fromAt),
      ended_at: first.spanTo === null ? null : iso(first.spanTo),
      hours: !spanned
        ? { rows: null, reason: noHourReason }
        : cut !== undefined
          ? { rows: null, reason: cut }
          : { rows: [...hourRows], reason: null },
      open_ms: spanned
        ? shared.has(key)
          ? { value: exactMs(openNs), reason: sharedTimeReason }
          : { value: exactMs(openNs), reason: null }
        : { value: null, reason: noHourReason },
      // A membership count does not depend on the cut, so the session keeps its place in the
      // counts; its times may hold hours the cut could not establish, which `parts_may_include`
      // says part by part.
      ...mayInclude(splitOf(parts, partsReason, split), cut),
      states: statesOf(statesNs),
      ...toolList(toolRows, callsReason, split.toolWork),
      calls,
      usd:
        costReason === null
          ? { value: cost?.usd ?? 0, reason: null }
          : { value: null, reason: costReason },
    };
    return {
      facts,
      parts,
      workUnknown,
      statesNs,
      toolRows,
      openNs: spanned ? openNs : null,
      split,
      cut,
      unpublished: null,
    };
  });
  const sharedOnly = [...shared]
    .filter(([key]) => !bySession.has(key))
    .map(([, row]): SeamSession => {
      const toolRows = callsReason === null ? [] : null;
      return {
        facts: {
          host: row.host,
          session_id: row.sessionId,
          role: row.role,
          issue_key: row.issueKey,
          started_at: iso(row.spanFrom ?? read.from),
          ended_at: row.spanTo === null ? null : iso(row.spanTo),
          hours: { rows: [], reason: null },
          open_ms: { value: exactMs(0n), reason: sharedTimeReason },
          ...splitOf(zeroParts(), null),
          states: {},
          ...toolList(toolRows, callsReason),
          calls:
            callsReason === null
              ? { model_calls: 0, unpriced: 0, reason: null }
              : { reason: callsReason },
          usd:
            callsReason === null
              ? { value: 0, reason: null }
              : { value: null, reason: callsReason },
        },
        parts: zeroParts(),
        workUnknown: false,
        statesNs: new Map(),
        toolRows,
        openNs: 0n,
        split: designMembers,
        cut: undefined,
        unpublished: null,
      };
    });
  return [...published, ...sharedOnly, ...readUnpublishedTies(db, read, experiment)].sort((a, b) =>
    sessionKey(a.facts.host, a.facts.session_id) < sessionKey(b.facts.host, b.facts.session_id)
      ? -1
      : 1
  );
}

type UnpublishedRow = {
  host: string;
  sessionId: string;
  role: string;
  issueKey: string | null;
  startedAt: number;
  spanFrom: number | null;
  spanTo: number | null;
  unmeasured: 0 | 1;
};

/**
 * The label's ties in the window whose sessions have no published hour in it: a tie still counts
 * as a session when its hours are unpublished (API design: "If a tie is present and its hours are
 * unpublished, the tie still counts as a session"), and the reader's population, which holds only
 * the span inside each tie, leaves it out. A launch's row has no tie: it belongs over its span.
 */
function readUnpublishedTies(db: Database, read: ExperimentRead, member: string): SeamSession[] {
  const { scope, generation } = read.receipt;
  if (scope.kind !== "label") return [];
  const rows = db
    .query<UnpublishedRow, Bindings>(
      // SQLite answers a missed row-value NOT IN by scanning its whole list, once per row, so the
      // held sessions are an anti-join: one list, and one index lookup per tie.
      `WITH held AS MATERIALIZED (
         SELECT host, session_id FROM temp.experiment_read_sessions
         WHERE from_at < $to AND to_at > $from
         UNION SELECT host, session_id FROM temp.experiment_read_shared
         WHERE from_at < $to AND to_at > $from
       ), ties AS (
         SELECT host, session_id, role, started_at, ended_at FROM experiment_memberships m
         WHERE experiment_id = $member AND evidence = '["issue_label"]' AND ${labelTieInWindowSql("m")}
           AND NOT EXISTS (SELECT 1 FROM held h WHERE h.host = m.host AND h.session_id = m.session_id)
       ), legion AS (${labelTieLegionSql("ties", "$member")})
       SELECT t.host, t.session_id AS sessionId, coalesce(l.role, t.role, 'unknown') AS role,
         l.issue_key AS issueKey, t.started_at AS startedAt, s.from_at AS spanFrom,
         s.to_at AS spanTo, ${workNotMeasuredSql("t")} AS unmeasured
       FROM ties t LEFT JOIN legion l USING (host, session_id)
         LEFT JOIN ${sessionSpans(db, generation)} s USING (host, session_id)`
    )
    .all({ member, from: read.from, to: read.to });
  return rows.map((row) => ({
    facts: {
      host: row.host,
      session_id: row.sessionId,
      role: row.role,
      issue_key: row.issueKey,
      started_at: iso(row.spanFrom ?? row.startedAt),
      ended_at: row.spanTo === null ? null : iso(row.spanTo),
      hours: { rows: null, reason: noHourReason },
      open_ms: { value: null, reason: noHourReason },
      ...splitOf(null, noHourReason),
      states: {},
      ...toolList(null, noHourReason),
      calls: { reason: noHourReason },
      usd: { value: null, reason: noHourReason },
    },
    parts: null,
    workUnknown: true,
    statesNs: new Map(),
    toolRows: null,
    openNs: null,
    split: unknownSplit(noHourReason),
    cut: undefined,
    unpublished: { unmeasured: row.unmeasured === 1 },
  }));
}

/**
 * The other sessions' tool time by class, exact to the nanosecond, with its starts, in the pieces
 * the reader counted for the project (`otherSessionPeriods`).
 */
function readOtherTools(db: Database, read: ExperimentRead): ToolRow[] {
  return db
    .query<{ class: string; ns: string; starts: number }, Bindings>(
      // The sum is read as text: a float could not hold a long, much overlapped class total.
      `SELECT class, CAST(sum(ns) AS TEXT) AS ns, sum(calls) AS starts
       FROM (${toolRowsSql({ periods: otherSessionPeriods })}) GROUP BY class`
    )
    .all({ from: read.from, to: read.to, ...(read.trims ?? { fromTrimNs: 0, toTrimNs: 0 }) })
    .map((row) => ({ class: row.class, ns: BigInt(row.ns), starts: row.starts }));
}

const kindOf = (kind: "proof" | "proofChange" | "other" | "unknown") =>
  kind === "proofChange" ? "proof_change" : kind;

/** The reader's delivered changes in the answer's members. */
function deliveredOf(delivered: Experiment["delivered"]): ItemFacts["delivered"] {
  return {
    repositories: [...new Set(delivered.repositories.map(({ repo }) => repo))],
    merges: delivered.merges,
    proofs: delivered.proofs,
    proof_changes: delivered.proofChanges,
    unknown: delivered.unknown,
    reason: delivered.reason,
    days: delivered.days.map(({ day, merges, proofs, proofChanges }) => ({
      day,
      merges,
      proofs,
      proof_changes: proofChanges,
    })),
    pulls: delivered.pulls.map((pull) => ({
      repo: pull.repo,
      number: pull.number === null || pull.number === 0 ? null : pull.number,
      sha: pull.sha,
      merged_at: pull.mergedAt,
      kind: kindOf(pull.kind),
      changed_paths: pull.changedPaths ?? [],
    })),
    commits: delivered.commits.flatMap((commit) =>
      commit.committedAt === null
        ? []
        : [
            {
              repo: commit.repo,
              sha: commit.sha,
              committed_at: commit.committedAt,
              kind: kindOf(commit.kind),
              changed_paths: commit.changedPaths ?? [],
            },
          ]
    ),
  };
}

/** A source named by its publication time: `version` and `published_at` are that one instant. */
function timedSource(observedAt: string | null, publishedAt: string | null, reason: string | null) {
  return {
    observed_at: observedAt,
    version: publishedAt,
    published_at: publishedAt,
    reason: publishedAt === null ? (reason ?? "the source names no publication") : reason,
  };
}

/** The item's own record and its source, as the item sends them. */
type ItemRecord = {
  record: NonNullable<ItemFacts["record"]>;
  source: ItemFacts["sources"]["record"];
};

/**
 * The item's own record and its source, from the record of the item's one experiment
 * (`readExperimentRecord`): one selection keeps one record, so it has one run. The run's reason is
 * the record's `reason` while the window shows no reading of it; beside readings it is
 * `readings_unknown`, which says what they may miss, such as a window past the record's last read.
 * A run kept without a name has a null `run_name`, as one without an ID has a null `run_id`.
 */
export function itemRecord(
  record: Experiment["record"],
  source: Experiment["sources"]["record"]
): ItemRecord {
  const [run, ...more] = record.runs;
  if (run === undefined || more.length > 0)
    throw new Error(`The record of one experiment gave ${record.runs.length} runs.`);
  const unknown = run.readings.length === 0;
  return {
    record: {
      metrics: record.metrics,
      run_id: run.runId || null,
      run_name: run.runName || null,
      repository: run.repository || null,
      readings: run.readings,
      reason: unknown ? (run.reason ?? "the record holds no reading in the window") : null,
      readings_unknown: unknown ? null : run.reason,
    },
    source: timedSource(
      source.observedAt,
      source.version,
      source.reason ?? (unknown ? run.reason : null)
    ),
  };
}

/** The record of the selection's one experiment over the exact window, as the item sends it. */
function windowRecord(db: Database, member: string, window: ExactWindow) {
  const ceilMs = (ns: bigint) => Number((ns + nanosPerMs - 1n) / nanosPerMs);
  const { record, source } = readExperimentRecord(
    db,
    [member],
    ceilMs(window.fromNs),
    ceilMs(window.toNs)
  );
  return itemRecord(record, source);
}

/**
 * The item of a window wholly outside the read model: every number null, with the reader's own
 * coverage text as its reason. Nothing of the window is admitted, so it names the window the
 * caller asked for.
 */
function uncoveredItem(
  selection: { experiment: string; label: string | null; window: ExactWindow },
  coverage: string,
  own: ItemRecord
): ItemFacts {
  const unknown = known(null, coverage);
  return {
    experiment: selection.experiment,
    label: selection.label,
    window: selection.window,
    read: { reason: coverage },
    cost: { usd: unknown, calls: { reason: coverage } },
    others: {
      hosts: [],
      sessions: unknown,
      usd: unknown,
      tools: [],
      tools_unknown: coverage,
      tools_work_unknown: null,
    },
    delivered: {
      repositories: [],
      merges: null,
      proofs: null,
      proof_changes: null,
      unknown: null,
      reason: coverage,
      days: [],
      pulls: [],
      commits: [],
    },
    grades: { measures: [], reason: coverage },
    record: own.record,
    sources: {
      sessions: timedSource(null, null, coverage),
      calls: timedSource(null, null, coverage),
      merges: timedSource(null, null, coverage),
      grades: timedSource(null, null, coverage),
      record: own.source,
    },
    notes: [],
  };
}

/**
 * The item of an ID whose rows select no session (`requireExperiment`): each number its sessions
 * give is null with `reason`. Its merges and grades are read by the ID alone, so they stand.
 */
function unmappedItem(facts: ItemFacts, reason: string): ItemFacts {
  const unknown = known(null, reason);
  const { durationsNs: _durations, ...kept } = facts;
  return {
    ...kept,
    read: { reason },
    cost: { usd: unknown, calls: { reason } },
    others: {
      hosts: [],
      sessions: unknown,
      usd: unknown,
      tools: [],
      tools_unknown: reason,
      tools_work_unknown: null,
    },
    sources: {
      ...facts.sources,
      sessions: timedSource(facts.sources.sessions.observed_at, null, reason),
      calls: timedSource(facts.sources.calls.observed_at, null, reason),
    },
  };
}

/**
 * Why a figure that sums, counts or ranks an experiment's sessions is not known: the store does not
 * show its records of which sessions belong complete through the window's end.
 */
export const membershipUnproved =
  "the store does not yet show whether its records of which sessions belong to the experiment are complete, so a sum over its sessions could leave some out";

/**
 * The window's end as the coverage keeps times, in whole milliseconds: rounded up, so a window
 * that ends inside a millisecond needs that whole millisecond proved.
 */
const coveredEnd = (window: ExactWindow) => Number((window.toNs + nanosPerMs - 1n) / nanosPerMs);

/**
 * Whether the store shows each source of an experiment's membership (its issue ties and its own
 * label records) complete through `window`'s end.
 */
function experimentMembershipProved(db: Database, window: ExactWindow): boolean {
  const rows = db
    .query<MembershipCoverageRow, [string]>(
      "SELECT source, complete_through FROM coverage WHERE source IN (SELECT value FROM json_each(?1))"
    )
    .all(JSON.stringify(membershipSources.experiment));
  return membershipProved(rows, membershipSources.experiment, coveredEnd(window));
}

/**
 * The membership reason of an item, naming each host of its sessions whose transcripts the store
 * has not loaded through the window's end, as a session of the experiment there could be one it
 * does not show yet. A host none of whose sessions the read holds cannot be named.
 */
function unprovedReason(db: Database, hosts: readonly string[], window: ExactWindow): string {
  const end = coveredEnd(window);
  const lagging = db
    .query<
      {
        host: string;
        through: number | null;
        complete: number | null;
        rows: number;
        held: number | null;
      },
      [string]
    >(
      `SELECT h.value AS host, max(c.through) AS through, max(c.complete_through) AS complete,
         count(c.source) AS rows, t.held_since AS held
       FROM (SELECT DISTINCT value FROM json_each(?1)) h
       LEFT JOIN coverage c ON c.source = 'transcripts' AND c.host = h.value
       LEFT JOIN transcript_holds t ON t.host = h.value
       GROUP BY h.value ORDER BY h.value`
    )
    .all(JSON.stringify(hosts))
    .filter(({ complete }) => complete === null || complete < end);
  if (lagging.length === 0) return membershipUnproved;
  const named = lagging.map(({ host, through, rows, held }) => {
    const committed =
      through === null ? "no committed load" : `last committed load ${time(through)}`;
    if (rows === 0) return `${host} (no load record)`;
    return held === null
      ? `${host} (${committed})`
      : `${host} (held since ${time(held)}; ${committed})`;
  });
  return `${membershipUnproved}; sessions could be missing from these hosts, whose transcripts are not loaded to the window's end: ${named.join(", ")}`;
}

/**
 * A split of sums over the sessions that is not known, such as while membership is not proved:
 * each part null with `reason`, a part already null with its own reason.
 */
function nulledSplit(split: SplitFacts, reason: string): SplitFacts {
  return {
    parts: Object.fromEntries(
      partNames.map((part) => [part, null])
    ) as unknown as SplitFacts["parts"],
    parts_unknown: partNames.map(
      (part) => split.parts_unknown.find((own) => own.part === part) ?? { part, reason }
    ),
    parts_may_include: [],
  };
}

/**
 * A tool list while membership is not proved. Its times are sums over the sessions, and an empty
 * list says that none of them called a tool, so either way it is no list. One that was no list
 * already keeps its reason; the reason beside a listed class explains a partial list, not none.
 */
function unprovedTools(tools: ToolFacts, reason: string): ToolFacts {
  return tools.tools.length === 0 && tools.tools_unknown !== null
    ? tools
    : { tools: [], tools_unknown: reason, tools_work_unknown: null };
}

/**
 * `facts` while the store does not show the experiment's membership complete: each figure that
 * sums, counts or ranks its sessions is null with `reason`, and a figure already null keeps its
 * own reason. A session row, the hosts of the other sessions, the merges and the grades hold
 * whatever sessions the store has not shown, so they stand.
 */
function unprovedItem(facts: ItemFacts, reason: string): ItemFacts {
  const { durationsNs: _durations, ...kept } = facts;
  const { read, cost, others } = facts;
  const unknown = known(null, reason);
  const role = (own: RoleFacts): RoleFacts => ({
    ...own,
    ...nulledSplit(own, reason),
    ...unprovedTools(own, reason),
    sessions: null,
    sessions_unknown: own.sessions_unknown ?? { reason: "membership_not_proved", detail: reason },
    states: {},
    calls: own.calls.reason === null ? { reason } : own.calls,
    usd: own.usd.value === null ? own.usd : unknown,
    unmeasured: null,
  });
  return {
    ...kept,
    notProved: reason,
    read:
      "reason" in read
        ? read
        : {
            sessions: read.sessions,
            roles: read.roles.map(role),
            total: {
              ...nulledSplit(read.total, reason),
              ...unprovedTools(read.total, reason),
              open_ms: read.total.open_ms.value === null ? read.total.open_ms : unknown,
              unmeasured: null,
            },
          },
    cost: {
      usd: cost.usd.value === null ? cost.usd : unknown,
      calls: cost.calls.reason === null ? { reason } : cost.calls,
    },
    others: {
      ...unprovedTools(others, reason),
      hosts: others.hosts,
      sessions: others.sessions.value === null ? others.sessions : unknown,
      usd: others.usd.value === null ? others.usd : unknown,
    },
  };
}

/**
 * Whether the refresh could not read the store's session invalidations: its receipt holds the
 * replica notice of `sessionInvalidationTable`.
 */
function sessionInvalidationsMissed(coverage: Experiment["receipt"]["coverage"]): boolean {
  return coverage.some(
    ({ source, state, detail }) =>
      source === sessionInvalidationTable &&
      state === "unknown" &&
      detail === replicaStatusUnavailable
  );
}

/**
 * `facts` while the refresh could not read the store's session invalidations: a missed
 * invalidation means a session's rows may have changed after the read, so the time the rows give
 * (the hours, the time open, and the split with its states) of each session, each role and the
 * total is null with `reason`, and a figure already null keeps its own reason. The session counts
 * and the unmeasured sessions come from ties, which that source does not feed, so they stand. The
 * tool time and cost already wait on the store's check of the saved tool time (`proveItemTools`),
 * which fails while the store does not show its session invalidations ready.
 */
function invalidationsMissedItem(facts: ItemFacts, reason: string): ItemFacts {
  const { read } = facts;
  if ("reason" in read) return facts;
  const { durationsNs: _durations, ...kept } = facts;
  const unknown = known(null, reason);
  return {
    ...kept,
    read: {
      sessions: read.sessions.map((session) => ({
        ...session,
        ...nulledSplit(session, reason),
        hours: session.hours.rows === null ? session.hours : { rows: null, reason },
        open_ms: session.open_ms.value === null ? session.open_ms : unknown,
        states: {},
      })),
      roles: read.roles.map((role) => ({ ...role, ...nulledSplit(role, reason), states: {} })),
      total: {
        ...read.total,
        ...nulledSplit(read.total, reason),
        open_ms: read.total.open_ms.value === null ? read.total.open_ms : unknown,
      },
    },
  };
}

/**
 * An experiment with no membership row at all is NOT_FOUND, whatever the window (API design, the
 * refusals: "no session has the ID"). A label's key names its rows, and an ID the rows the launch
 * itself names, as the item selects them (`experimentScopeSql`): the launcher's transcript path,
 * or the `experiment:<id>` tag of a pod's span. Any other row of an ID, such as one kept from a
 * repository's folder, proves that the experiment exists but selects no session (decision 10):
 * until the pipeline maps an earlier launch to its sessions, they are unknown, and this gives the
 * reason.
 */
function requireExperiment(db: Database, experiment: string): string | null {
  const { found, launched } = db
    .query<{ found: number; launched: number }, [string]>(
      `SELECT EXISTS (SELECT 1 FROM experiment_memberships WHERE experiment_id = ?1) AS found,
         instr(?1, '/') > 0 OR EXISTS (
           SELECT 1 FROM experiment_memberships WHERE experiment_id = ?1
             AND EXISTS (SELECT 1 FROM json_each(evidence)
               WHERE value IN ('experiment_path', 'experiment_tag'))
         ) AS launched`
    )
    .get(experiment) ?? { found: 0, launched: 0 };
  if (!found)
    throw new ProblemError(
      "NOT_FOUND",
      `No session of the data set has the experiment ${experiment}.`
    );
  return launched
    ? null
    : "no session of the data set has this ID's launcher transcript path, and the pipeline gives no mapping yet of an earlier launch's repositories and agent hosts to its sessions";
}

/**
 * The member of the item that each replica-checked source feeds. A notice of another source
 * becomes a note, except the grade runs', which the grades carry. A notice says that the source
 * may be incomplete, not that a number is unknown, so it stands beside the number; the hours have
 * no reason beside a known count (API design: "When the count is known, `hours_unknown` is
 * null"), so the notices of the sources they come from are notes.
 */
const replicaMember: Record<string, keyof Notices> = {
  "transcripts.sessions": "sessions",
  "transcripts.loads": "sessions",
  "transcripts.load_starts": "sessions",
  "events.session_batches": "sessions",
  "transcripts.usage": "usd",
  "events.tool_call_days": "tools",
};

/**
 * The page's coverage lines the item has no receipt for, in the page's own words: a replica
 * notice reaches the reason of the member its source feeds (as the collection words it), new
 * sessions being added and a span membership line that is not complete reach `sessions_unknown`
 * (the v1 reader's `sessions_partial`), saved history the replica check did not verify is a note
 * in the replica notices' words, and the tool-day cut limit is a note beside the reader's own
 * notes. Those already hold the line on the experiment's tool time and model cost word for word:
 * its hold, or the store's failed check of the saved tool time, is the cost's reason or a note of
 * its own.
 */
function coverageNotices(
  coverage: Experiment["receipt"]["coverage"],
  readerNotes: readonly string[]
): { notices: Notices; notes: string[] } {
  const notices: Notices = {};
  const notes = [...readerNotes];
  const add = (member: keyof Notices, words: string) => {
    notices[member] = notices[member] === undefined ? words : `${notices[member]} ${words}`;
  };
  for (const { source, state, detail } of coverage) {
    if (state === "unknown" && detail === replicaStatusUnavailable) {
      const member = replicaMember[source];
      const words = `${source}. ${replicaStatusUnavailable}`;
      if (member !== undefined) add(member, words);
      else if (source !== "events.graded_runs") notes.push(words);
    } else if (source === sessionsBeingAddedSource)
      add("sessions", detail ?? "New sessions are being added to this data set.");
    else if (source === spanMembershipSource && state !== "complete" && detail !== null)
      add("sessions", detail);
    else if (state === "unknown" && detail === uncheckedSurfaceHistory)
      notes.push(`${source}. ${uncheckedSurfaceHistory}`);
    else if (source === toolDaySource && detail !== null && !notes.includes(detail))
      notes.push(detail);
  }
  return { notices, notes };
}

/** The v2 item's selection: a project's label, or the top-level experiment ID. */
export type ItemSelection = {
  project: string | null;
  experiment: string;
  label: string | null;
  window: ExactWindow;
};

// A project's label holds the membership rows of `<KEY>/experiment:<id>`, and the top-level ID
// those of the ID itself; a launch of one ID and a project's label of it are different members
// of the same experiment. The page's selection splits them the same way (`experimentScopeOf`),
// so the page's reader and this item hold the same sessions.
function itemScope({ project, experiment, label }: ItemSelection): Selection["scope"] {
  return project !== null && label !== null
    ? { kind: "label", project, label }
    : { kind: "experiments", ids: [experiment] };
}

/**
 * Asks the store about the saved tool time that the item of `selection` would show
 * (`proveSavedTools`), before the read: the v1 Experiment route's check (#16939). A publication
 * during the store's answer makes the proof another generation's, so the check runs again once;
 * a read that still finds another generation shows its tool time and cost as unknown. A window
 * outside the read model has no saved tool time to check (null).
 */
export async function proveItemTools(
  model: ReadModel,
  store: StoreReader,
  selection: ItemSelection,
  signal: AbortSignal
): Promise<ToolProof | null> {
  let proof: ToolProof | null = null;
  for (let attempt = 0; attempt < 2; attempt += 1) {
    const saved = withCoveredSelection(
      model,
      { scope: itemScope(selection), window: windowText(selection.window) },
      (read) => ({ generation: read.receipt.generation, cuts: savedToolCuts(model.db, read) }),
      () => null
    );
    if (saved === null) return null;
    proof = await proveSavedTools(store, saved.generation, saved.cuts, signal);
    if (model.current()?.id === proof.generation) break;
  }
  return proof;
}

/**
 * The experiment reader's numbers for one experiment, as the item mapper takes them: the label's
 * project and experiment ID, or the ID alone for the top-level item, over the exact window. The
 * one place where the item routes read the read model.
 * `tools` is the store's check of the saved tool time (`proveItemTools`); only the hosts it
 * verified show tool time and cost (`verifiedToolsOf`).
 * `sessions: "prepared"` reads a population a caller built for a window holding this one
 * (`readPeriodItems`); only a caller that knows the population is this selection's may give it.
 * `issues: true` adds the window's issue contributions, read from the same population and data set
 * and from the selection's own issues alone.
 */
export function readItemFromExperimentReader(
  model: ReadModel,
  selection: ItemSelection,
  tools: ToolProof | null,
  options: { sessions?: "prepared"; issues?: true } = {}
): ItemFacts {
  const { experiment } = selection;
  const scope = itemScope(selection);
  const member =
    scope.kind === "label" ? experimentLabelKey(scope.project, scope.label) : experiment;
  const project = selection.project ?? (process.env.ACTIVITY_EXPERIMENT_PROJECT || undefined);
  return withCoveredSelection(
    model,
    { scope, window: windowText(selection.window) },
    (read): ItemFacts => {
      if (selection.project !== null) requireProject(model.db, selection.project);
      const window = admittedWindow(selection.window, read);
      const { item, sessions: reads } = readExperimentWithCost(
        model.db,
        read,
        { project },
        options,
        verifiedToolsOf(model.db, read, tools)
      );
      // An exact window reads whole milliseconds and trims them (`withExperimentSelection`), so
      // the reader gives each session's nanoseconds.
      if (reads === null) throw new Error("The experiment reader gave no session nanoseconds.");
      const sessions = readSessions(model.db, read, member, item, reads, window);
      const unmapped =
        sessions.length === 0 && item.total.sessions === 0
          ? requireExperiment(model.db, member)
          : null;
      const callsReason = item.tools.state === "costed" ? null : item.tools.reason;
      // Unmeasured sessions are counted with the sessions (API design: "`total.unmeasured` comes
      // from the same read ... `sessions_unknown` is its reason too"), so while their records are
      // not of this data set each session count is null with that reason, and the rest stands.
      const unmeasuredUnknown =
        item.total.unmeasured === null || item.roles.some(({ unmeasured }) => unmeasured === null)
          ? {
              reason: "unmeasured_not_current",
              detail: "the records of unmeasured work are not of this data set",
            }
          : null;
      const readerRoles = new Map(item.roles.map((role) => [role.role, role]));
      const tiedOnly = sessions
        .map(({ facts }) => facts.role)
        .filter((role) => !readerRoles.has(role));
      const roleNames = [...readerRoles.keys(), ...new Set(tiedOnly.toSorted())];
      const unmeasuredTies = (own: readonly SeamSession[]) =>
        own.filter(({ unpublished }) => unpublished?.unmeasured).length;
      const roles = roleNames.map((name) => {
        const role = readerRoles.get(name);
        const own = sessions.filter(({ facts }) => facts.role === name);
        const unpublished = own.filter((session) => session.unpublished !== null);
        // The reader's cost of the role misses each tie it does not count.
        const missingUsd = unpublished[0]?.facts.usd.reason ?? null;
        return {
          role: name,
          sessions: unmeasuredUnknown === null ? (role?.sessions ?? 0) + unpublished.length : null,
          sessions_unknown: unmeasuredUnknown,
          ...mayInclude(
            summedSplit(own, role?.parts ?? null, role?.workMsReason ?? null),
            cutOf(own)
          ),
          states:
            role === undefined || role.states === null || own.some(({ workUnknown }) => workUnknown)
              ? {}
              : summedStates(own),
          ...summedTools(own, callsReason),
          calls: summedCalls(own.map(({ facts }) => facts.calls)),
          usd:
            role !== undefined && (role.usd === null || missingUsd === null)
              ? known(role.usd, role.usdReason)
              : known(null, missingUsd),
          unmeasured:
            unmeasuredUnknown === null ? (role?.unmeasured ?? 0) + unmeasuredTies(own) : null,
        };
      });
      const unopened = sessions.find(({ openNs }) => openNs === null);
      // A known open time keeps a session's note that some of its time is left out.
      const openNote = sessions.flatMap(({ facts }) => facts.open_ms.reason ?? [])[0];
      const openNs = sessions.reduce((sum, { openNs }) => sum + (openNs ?? 0n), 0n);
      const totalNs = summedNs(sessions, item.total.parts);
      const totalSplit = summedMembers(sessions.map(({ split }) => split));
      const roleWorkNs = new Map<string, bigint>();
      for (const role of item.roles) {
        const own = summedNs(
          sessions.filter(({ facts }) => facts.role === role.role),
          role.parts
        );
        if (own !== null) roleWorkNs.set(role.role, own.work);
      }
      const { cost, others, sources } = item;
      const own = itemRecord(item.record, sources.record);
      // API design: "`version` names the newest publication that the server read for the window:
      // the newest `published_at` of the session-hour rows for `sessions` and `calls`". This read
      // model publishes its hours as one generation, so that is the generation's time once the
      // read used an hour of the window, and the calls' rows are of it only when their surface
      // was prepared in it.
      const hourPublication = sessions.some(
        ({ facts }) => (publishedHours(facts.hours.rows, window) ?? 0) > 0
      )
        ? item.receipt.publishedAt
        : null;
      const unpublished = sessions.find((session) => session.unpublished !== null);
      const unknownCalls = sessions.find(({ facts }) => facts.calls.reason !== null)?.facts.calls;
      const facts: ItemFacts = {
        experiment,
        label: selection.label,
        window,
        read: {
          sessions: sessions.map(({ facts }) => facts),
          roles,
          total: {
            ...mayInclude(
              summedSplit(sessions, item.total.parts, item.total.workMsReason ?? null),
              cutOf(sessions)
            ),
            ...summedTools(sessions, callsReason),
            open_ms:
              unopened?.facts.open_ms ??
              (openNote === undefined
                ? { value: exactMs(openNs), reason: null }
                : { value: exactMs(openNs), reason: openNote }),
            unmeasured:
              unmeasuredUnknown === null && item.total.unmeasured !== null
                ? item.total.unmeasured + unmeasuredTies(sessions)
                : null,
          },
        },
        // The counts each duration above was made from. A class or part left out reads as its
        // millisecond number, or as unknown where that is null, never as 0 ns.
        durationsNs: {
          open: unopened === undefined ? openNs : undefined,
          parts: totalNs === null ? undefined : partsNsOf(totalNs, totalSplit),
          toolWork: callsReason === null ? (totalSplit.toolWork.byClass ?? undefined) : undefined,
          roleWork: roleWorkNs,
        } satisfies ComparisonDurationsNs,
        cost: {
          usd:
            cost === null
              ? known(null, callsReason)
              : cost.usd !== null && unpublished !== undefined
                ? known(null, unpublished.facts.usd.reason)
                : known(cost.usd, cost.usdReason),
          calls:
            cost === null || callsReason !== null
              ? { reason: callsReason ?? "the calls were not read" }
              : unknownCalls?.reason != null
                ? { reason: unknownCalls.reason }
                : {
                    model_calls: sessions.reduce(
                      (sum, { facts: { calls } }) =>
                        sum + (calls.reason === null ? calls.model_calls : 0),
                      0
                    ),
                    unpriced: cost.unpriced,
                    uncosted: cost.uncosted,
                    reason: null,
                  },
        },
        others:
          others === null
            ? {
                hosts: [],
                sessions: known(null, callsReason),
                usd: known(null, callsReason),
                tools: [],
                tools_unknown: callsReason,
                tools_work_unknown: null,
              }
            : {
                hosts: others.hosts,
                // The reader's reason stands beside a known count or cost: their unattributed
                // time is not in them.
                sessions:
                  others.sessions === null
                    ? known(null, others.sessionsReason ?? null)
                    : { value: others.sessions, reason: others.sessionsReason ?? null },
                usd:
                  others.usd === null
                    ? known(null, others.usdReason ?? null)
                    : { value: others.usd, reason: others.usdReason ?? null },
                ...toolList(
                  others.tools.length === 0 ? [] : readOtherTools(model.db, read),
                  others.toolsReason ?? null
                ),
              },
        delivered: deliveredOf(item.delivered),
        grades: itemGrades(item.graded),
        record: own.record,
        sources: {
          sessions: timedSource(
            sources.sessions.observedAt,
            hourPublication,
            hourPublication === null ? noHourRead : sources.sessions.reason
          ),
          calls: timedSource(
            sources.calls.observedAt,
            sources.calls.reason === null ? hourPublication : null,
            sources.calls.reason ?? (hourPublication === null ? noHourRead : null)
          ),
          merges: {
            observed_at: sources.merges.observedAt,
            version: sources.merges.version ?? null,
            published_at: sources.merges.publishedAt ?? null,
            reason:
              sources.merges.publishedAt == null
                ? (sources.merges.reason ?? "the merge facts name no publication")
                : sources.merges.reason,
          },
          grades: timedSource(
            sources.grades.observedAt,
            sources.grades.publishedAt ?? null,
            sources.grades.reason
          ),
          record: own.source,
        },
        ...coverageNotices(item.receipt.coverage, item.notes),
      };
      const unmappedOrFacts = unmapped === null ? facts : unmappedItem(facts, unmapped);
      const readFacts = sessionInvalidationsMissed(item.receipt.coverage)
        ? invalidationsMissedItem(unmappedOrFacts, sessionInvalidationsUnavailable)
        : unmappedOrFacts;
      const answered = experimentMembershipProved(model.db, window)
        ? readFacts
        : unprovedItem(
            readFacts,
            unprovedReason(
              model.db,
              sessions.map(({ facts }) => facts.host),
              window
            )
          );
      // The label's issues are the label's ties; the top-level ID's are the project's issues, as
      // the project of its merges and grades (API design, "Membership and role, at the API
      // boundary": "the same scope bounds the hours and totals").
      return options.issues
        ? {
            ...answered,
            issues: itemIssueSamples(
              model.db,
              read.receipt.generation,
              answered,
              scope.kind === "label" ? { kind: "label", member } : { kind: "project", project }
            ),
          }
        : answered;
    },
    (coverage) => {
      if (selection.project !== null) requireProject(model.db, selection.project);
      requireExperiment(model.db, member);
      return uncoveredItem(selection, coverage, windowRecord(model.db, member, selection.window));
    }
  );
}

/**
 * One selection's whole window and the periods inside it, read as one pass over the sessions: the
 * periods read the population the whole window built, which holds every session any of them can
 * hold (`windowedExperimentMembers` takes the sessions that overlap the window, and a period lies
 * inside it). Building it again for each period costs as much as the rest of a period's read.
 *
 * A period that the whole window does not hold, or a whole window that read no sessions, reads its
 * own population: the numbers are the period's either way. The whole window alone carries its
 * issue contributions, read before a period reads its population. The store's check of the whole
 * window's saved tool time (`tools`) serves each period, whose saved rows are the window's.
 */
export function readPeriodItems(
  model: ReadModel,
  selection: ItemSelection,
  periods: readonly ExactWindow[],
  tools: ToolProof | null
): { window: ItemFacts; periods: ItemFacts[] } {
  const window = readItemFromExperimentReader(model, selection, tools, { issues: true });
  const read = "reason" in window.read ? null : selection.window;
  return {
    window,
    periods: periods.map((period) =>
      readItemFromExperimentReader(
        model,
        { ...selection, window: period },
        tools,
        read !== null && period.fromNs >= read.fromNs && period.toNs <= read.toNs
          ? { sessions: "prepared" }
          : {}
      )
    ),
  };
}

function summedCalls(calls: readonly CallFacts[]): CallFacts {
  const unknown = calls.find((call) => call.reason !== null);
  if (unknown !== undefined) return unknown;
  return calls.reduce<CallFacts>(
    (sum, call) =>
      sum.reason === null && call.reason === null
        ? {
            model_calls: sum.model_calls + call.model_calls,
            unpriced: sum.unpriced + call.unpriced,
            reason: null,
          }
        : sum,
    { model_calls: 0, unpriced: 0, reason: null }
  );
}
