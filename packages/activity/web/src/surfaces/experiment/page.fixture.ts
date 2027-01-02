import caseFile from "../../../../server/sources/mlflow-record-cases.json";
import { experimentItemSchema } from "../../../../shared/experiment-api";
import type { ExperimentItem } from "./item-query";

/*
 * One experiment as the `/api/v2` item route answers it, with every name made up. Each answer goes
 * through `experimentItemSchema`, the schema the server enforces, so a test renders only an answer
 * a server may send.
 */

type Item = ExperimentItem;
type Split = Pick<Item["total"], "parts" | "parts_unknown" | "parts_may_include">;
type Part = keyof Split["parts"];
type Session = Item["roles"][number]["top"][number];

export const reasons = {
  sessions: "the sessions read did not finish",
  calls: "the calls read did not finish",
  merges: "the merges read did not finish",
  grades: "the grades read did not finish",
} as const;
export type SourceName = keyof typeof reasons;
export const sourceNames = Object.keys(reasons) as SourceName[];
export const hour = 3_600_000;
export const mergesNotRead = "the merge facts were never read";
/** The reason of each grader count while the fixture's answer holds none. */
export const proofsUnknown = "no reading of the fixture's record in the window holds the count";
/** The reason of each figure per grader count while the count added none. */
export const noneAdded = "the grader counts none added in the window";
/** The reason of each figure per grader count while the count fell. */
export const countFell = "the grader counts fewer at the window's end than at its start";
export const causesUnread = "the time split's causes are not read by this fixture";
export const toolWorkUnread = "the fixture gives no tool work by class";
export const repo = "fixture-org/linux-exp-wren-one";
export const project = "WREN";
export const label = "experiment:wren-one";
export const experimentId = "wren-one";
export const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };
export const recordRunId = "5e0b7c3d9a1f42d8b6c0e7a9d3f15b84";
export const recordRunName = "Wren one";
export const recordRepository = "fixture-orchard/pear-lab";
export const recordNoReading = "the fixture's run holds no reading in this window";
/** What the fixture run's readings may miss: the window runs past the record's last read. */
export const recordPastRead =
  "its record was last read at 2026-12-21T13:00:00.000Z, so the window after that read is not read yet";
/** The record source's reason while the answer sends no record, as this fixture gives it. */
export const recordNotSent = "this fixture reads no record";
/** The record's eleven metrics, from the shared cases' expected record, not the page's code. */
export const recordMetricKeys = experimentItemSchema.shape.record
  .unwrap()
  .shape.metrics.parse(caseFile.cases[0]?.record.metrics);
/** The time of the fixture record's newest reading, which is its version and publication. */
export const recordNewest = "2026-12-21T12:00:00.000Z";

export const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
export const sha = (digit: string) => digit.repeat(40);

const partNames = Object.keys(experimentItemSchema.shape.total.shape.parts.shape) as Part[];

/** A time split whose given parts are known and every other part is null with `unknownReason`. */
export function split(known: Partial<Record<Part, number>>, unknownReason = causesUnread): Split {
  const parts = Object.fromEntries(partNames.map((part) => [part, known[part] ?? null]));
  return {
    parts: parts as Split["parts"],
    parts_unknown: partNames
      .filter((part) => known[part] === undefined)
      .map((part) => ({ part, reason: unknownReason })),
    parts_may_include: [],
  };
}

const openParts = (work: number, waiting: number) => ({
  work,
  waiting,
  stalled: 0,
  interrupted: 0,
  outside_classifier: 0,
  residual_gap: 0,
  unknown: 0,
});

export function session(sessionId: string, work: number, usd: number): Session {
  return {
    host: "box-1",
    session_id: sessionId,
    role: "prover",
    issue_key: "WREN-1",
    started_at: "2026-12-21T01:00:00.000Z",
    ended_at: "2026-12-21T06:00:00.000Z",
    hours: 5,
    hours_unknown: null,
    open_ms: work + 600_000,
    open_ms_unknown: null,
    ...split(openParts(work, 600_000)),
    states: { model: work / 2, tool_work: work / 2 },
    tools: [{ class: "bash", ms: 600_000, work_ms: null, starts: 30 }],
    tools_unknown: null,
    tools_work_unknown: toolWorkUnread,
    model_calls: 40,
    calls_unknown: null,
    usd,
    usd_unknown: null,
    unpriced: 0,
  };
}

const known = (observedAt: string, publishedAt: string) => ({
  observed_at: observedAt,
  version: publishedAt,
  published_at: publishedAt,
  reason: null,
});

export function fixture({
  old = null,
  neverRead = null,
  mergesUnknown = false,
  proofs = "known",
  unmeasured = 0,
  record = "none",
}: {
  /** A source whose newest publication is 185 minutes old, with its reason. */
  old?: SourceName | null;
  /** A source the server never read, with its reason. */
  neverRead?: SourceName | null;
  mergesUnknown?: boolean;
  /**
   * The grader's counts over the window: 9 point theorems and 45 proved functions added, none
   * added, a point count that fell by 2, or none read, each unknown with its reason. They are given
   * apart from `record`: the page shows each as the answer sends it.
   */
  proofs?: "known" | "none" | "fell" | "unknown";
  unmeasured?: number;
  /**
   * The record the answer sends: none (null, as a server with no record read sends it), one run
   * with readings, the same readings that may miss the window past the record's last read, or one
   * run with no reading in the window, unknown with its reason.
   */
  record?: "none" | "readings" | "partial" | "unknown";
} = {}): Item {
  const totalWork = 22.5 * hour;
  const totalUsd = 54;
  const graded = (start: number, end: number, total: number) =>
    proofs === "unknown"
      ? {
          start: null,
          end: null,
          added: null,
          from: null,
          through: null,
          covers_window: null,
          total: null,
          reason: proofsUnknown,
        }
      : {
          start,
          end,
          added: end - start,
          from: "2026-12-18T10:00:00.000Z",
          through: "2026-12-21T09:00:00.000Z",
          covers_window: true,
          total,
          reason: null,
        };
  const points = graded(
    proofs === "known" ? 3 : 12,
    proofs === "known" ? 12 : proofs === "fell" ? 10 : 12,
    41
  );
  const functions = {
    ...graded(100, proofs === "known" ? 145 : 100, 480),
    linked: proofs === "unknown" ? null : 5,
    unmeasured: proofs === "unknown" ? null : 20,
  };
  const perCount = (added: number | null) => {
    if (added !== null && added > 0)
      return {
        work_ms: Math.floor(totalWork / added),
        work_ms_reason: null,
        usd: totalUsd / added,
        usd_reason: null,
        added,
      };
    const reason = added === null ? proofsUnknown : added === 0 ? noneAdded : countFell;
    return { work_ms: null, work_ms_reason: reason, usd: null, usd_reason: reason, added };
  };
  const mergedPulls: Item["merged_pulls"] = mergesUnknown
    ? { repositories: [repo], merges: null, reason: mergesNotRead, days: [], pulls: [] }
    : {
        repositories: [repo],
        merges: 53,
        reason: null,
        days: [{ day: "2026-12-21T00:00:00.000Z", merges: 5 }],
        pulls: [
          { repo, number: 41, sha: sha("a"), merged_at: "2026-12-21T09:00:00.000Z" },
          { repo, number: 42, sha: sha("b"), merged_at: "2026-12-21T12:00:00.000Z" },
          { repo, number: 43, sha: sha("d"), merged_at: "2026-12-21T15:00:00.000Z" },
        ],
      };
  const tools = [{ class: "bash", ms: 600_000, work_ms: null, starts: 120 }];
  const published = ago(2);
  const item: Item = {
    experiment: experimentId,
    label,
    window,
    total: {
      sessions: 4,
      sessions_unknown: null,
      hours: 20,
      hours_unknown: null,
      open_ms: totalWork + 1_800_000,
      open_ms_unknown: null,
      ...split(openParts(totalWork, 1_800_000)),
      unmeasured,
      tools,
      tools_unknown: null,
      tools_work_unknown: toolWorkUnread,
    },
    roles: [
      {
        role: "prover",
        sessions: 4,
        sessions_unknown: null,
        hours: 20,
        hours_unknown: null,
        ...split(openParts(totalWork, 1_800_000)),
        states: { model: totalWork / 2, tool_work: totalWork / 2 },
        tools,
        tools_unknown: null,
        tools_work_unknown: toolWorkUnread,
        model_calls: 160,
        calls_unknown: null,
        usd: 48,
        usd_unknown: null,
        unpriced: 0,
        unmeasured,
        top: [session("s-1", hour, 12.5)],
        top_unknown: null,
      },
    ],
    cost: {
      usd: totalUsd,
      usd_unknown: null,
      model_calls: 180,
      unpriced: 0,
      uncosted: 0,
      calls_unknown: null,
    },
    others: {
      hosts: ["box-1"],
      sessions: 2,
      sessions_unknown: null,
      usd: 6,
      usd_unknown: null,
      tools: [{ class: "bash", ms: 60_000, work_ms: null, starts: 4 }],
      tools_unknown: null,
      tools_work_unknown: toolWorkUnread,
    },
    merged_pulls: mergedPulls,
    proofs: { points, functions },
    per_proof: { points: perCount(points.added), functions: perCount(functions.added) },
    grades: { measures: [], reason: "the scoped grade read is not available to this fixture" },
    record:
      record === "none"
        ? null
        : {
            metrics: recordMetricKeys,
            run_id: recordRunId,
            run_name: recordRunName,
            repository: recordRepository,
            readings:
              record === "unknown"
                ? []
                : [
                    {
                      at: "2026-12-21T09:00:00.000Z",
                      step: 11,
                      values: { "checked.points": 0, "total.points": 12 },
                    },
                    {
                      at: recordNewest,
                      step: 17,
                      values: { "checked.built.proofs": 31, "total.functions": 480 },
                    },
                  ],
            reason: record === "unknown" ? recordNoReading : null,
            readings_unknown: record === "partial" ? recordPastRead : null,
          },
    sources: {
      sessions: known(published, published),
      calls: known(published, published),
      merges: {
        observed_at: published,
        version: "merge-publication-7",
        published_at: published,
        reason: null,
      },
      grades: known(published, published),
      record:
        record === "readings" || record === "partial"
          ? known(published, recordNewest)
          : {
              observed_at: published,
              version: null,
              published_at: null,
              reason: record === "unknown" ? recordNoReading : recordNotSent,
            },
    },
    notes: ["The grades of this experiment are unknown: its grader did not run."],
  };
  for (const name of sourceNames) {
    const source = item.sources[name];
    if (name === old) {
      source.published_at = ago(185);
      if (name !== "merges") source.version = source.published_at;
      source.reason = reasons[name];
    }
    if (name === neverRead)
      item.sources[name] = {
        observed_at: null,
        version: null,
        published_at: null,
        reason: reasons[name],
      };
  }
  return experimentItemSchema.parse(item);
}
