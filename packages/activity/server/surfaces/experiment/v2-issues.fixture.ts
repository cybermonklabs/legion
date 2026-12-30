import { workTimeClassification } from "../../../shared/timeline";
import type { Model } from "../../model";
import { sessionSpans } from "../../model/session-spans";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import { workHours } from "../../model/work-sums";
import type { StoreReader } from "../../sources/store";
import { experimentIssueTimeRefresh, issueCoverageSql } from "./issue-time";
import { mergeFactsSurface } from "./merges";
import {
  day,
  hour,
  mergesRead,
  prepared,
  proofMerged,
  provedExperimentModel,
} from "./read.fixture";
import { experimentSurface } from "./storage";

/** A member session of `forest-exp-a` and of the label `ACME/experiment:forest-exp-a`. */
export interface IssueSession {
  host: string;
  sessionId: string;
  role: string;
  /** The membership's start. */
  memberFrom: number;
  span: readonly [number, number];
  /** Model work in the hour of `memberFrom` before it, outside the membership. */
  outsideMs?: number;
}

/** A row of the store's session split: issue key, attribution, issues and milliseconds. */
export type SplitRow = readonly [string, string, readonly string[], number];

/**
 * One session hour as the study's files hold it: its open milliseconds, its parts in the study's
 * order (work, waiting, stalled, interrupted, outside classifier, residual gap, unknown), and the
 * store's split rows of the hour. An hour with no open time is the store's alone.
 */
export interface IssueHour {
  host: string;
  sessionId: string;
  hour: number;
  open: number;
  parts: readonly [number, number, number, number, number, number, number];
  rows: readonly SplitRow[];
}

const current = workTimeClassification.classifierVersion;
/** The work state and classifier that gives each part, in the order of `IssueHour.parts`. */
const partStates = [
  ["model", current],
  ["message_wait", current],
  ["stalled", current],
  ["interrupted", current],
  ["outside_classifier", ""],
  ["residual_gap", ""],
  ["model", "r5-old"],
] as const;

const hourAt = (index: number) => day.from + index * hour;
const one = (key: string, attribution: string, ms: number): SplitRow => [
  key,
  attribution,
  [key],
  ms,
];

/**
 * The parity data set. Session a covers each rule that gives an issue weight: one issue, the same
 * issue under two attributions, two issues in an hour, shared and unattributed time beside an issue,
 * and the 1 ms of the session's end. Session b has an hour with no split row, and ends at 02:30
 * with two issues in that half hour and 100 s of it unsplit, more than the 1 ms of an end. Session
 * c joins at 01:30, so the store's split of the hours before is outside the selection, and its
 * 01:00 split exceeds the half hour it is open; its 02:00 split falls short of the open time in an
 * hour that does not hold its end.
 */
export const paritySessions: readonly IssueSession[] = [
  {
    host: "box-1",
    sessionId: "sess-a",
    role: "implementer",
    memberFrom: hourAt(0),
    span: [hourAt(0), hourAt(4)],
  },
  {
    host: "box-1",
    sessionId: "sess-b",
    role: "reviewer",
    memberFrom: hourAt(0),
    span: [hourAt(0), hourAt(2.5)],
  },
  {
    host: "box-2",
    sessionId: "sess-c",
    role: "implementer",
    memberFrom: hourAt(1.5),
    span: [hourAt(0), hourAt(8)],
    outsideMs: 1_800_000,
  },
];
export const parityHours: readonly IssueHour[] = [
  {
    host: "box-1",
    sessionId: "sess-a",
    hour: hourAt(0),
    open: 3_600_000,
    parts: [2_000_000, 1_000_000, 300_000, 100_000, 100_000, 50_000, 50_000],
    rows: [one("ACME-1", "claim", 3_600_000)],
  },
  {
    host: "box-1",
    sessionId: "sess-a",
    hour: hourAt(1),
    open: 3_600_000,
    parts: [1_500_000, 1_500_000, 0, 200_000, 200_000, 100_000, 100_000],
    rows: [
      one("ACME-1", "claim", 2_000_000),
      one("ACME-1", "visit", 400_000),
      one("ACME-2", "visit", 1_200_000),
    ],
  },
  {
    host: "box-1",
    sessionId: "sess-a",
    hour: hourAt(2),
    open: 3_600_000,
    parts: [3_000_000, 600_000, 0, 0, 0, 0, 0],
    rows: [["", "shared", ["ACME-1", "ACME-2"], 600_000], one("ACME-1", "claim", 3_000_000)],
  },
  {
    host: "box-1",
    sessionId: "sess-a",
    hour: hourAt(3),
    open: 3_600_000,
    parts: [2_400_000, 1_100_000, 50_000, 0, 0, 49_999, 0],
    rows: [["", "unattributed", [], 1_000_000], one("ACME-3", "inherited", 2_599_999)],
  },
  {
    host: "box-1",
    sessionId: "sess-b",
    hour: hourAt(0),
    open: 3_600_000,
    parts: [1_800_000, 1_800_000, 0, 0, 0, 0, 0],
    rows: [one("ACME-2", "visit", 3_600_000)],
  },
  {
    host: "box-1",
    sessionId: "sess-b",
    hour: hourAt(1),
    open: 3_600_000,
    parts: [2_600_000, 1_000_000, 0, 0, 0, 0, 0],
    rows: [],
  },
  {
    host: "box-1",
    sessionId: "sess-b",
    hour: hourAt(2),
    open: 1_800_000,
    parts: [1_000_000, 800_000, 0, 0, 0, 0, 0],
    rows: [one("ACME-1", "claim", 900_000), one("ACME-2", "claim", 800_000)],
  },
  {
    host: "box-2",
    sessionId: "sess-c",
    hour: hourAt(0),
    open: 0,
    parts: [0, 0, 0, 0, 0, 0, 0],
    rows: [one("ACME-3", "claim", 3_600_000)],
  },
  {
    host: "box-2",
    sessionId: "sess-c",
    hour: hourAt(1),
    open: 1_800_000,
    parts: [1_200_000, 600_000, 0, 0, 0, 0, 0],
    rows: [one("ACME-3", "claim", 3_600_000)],
  },
  {
    host: "box-2",
    sessionId: "sess-c",
    hour: hourAt(2),
    open: 3_600_000,
    parts: [3_000_000, 600_000, 0, 0, 0, 0, 0],
    rows: [one("ACME-3", "claim", 3_000_000)],
  },
  {
    host: "box-2",
    sessionId: "sess-c",
    hour: hourAt(3),
    open: 3_600_000,
    parts: [3_600_000, 0, 0, 0, 0, 0, 0],
    rows: [one("ACME-3", "claim", 3_600_000)],
  },
];

/**
 * A store that answers the split read (`experimentIssueTimeRefresh`) from `hours`: the coverage
 * receipt, settled through `coverage.markerThrough` (the day's end unless given), and each asked
 * session's rows in each asked hour. It names the hours each statement asked for, in `asked`.
 */
export function splitStore(
  hours: readonly IssueHour[],
  asked: number[][] = [],
  coverage: { markerThrough: number | null; completeFrom: number | null } = {
    markerThrough: day.to,
    completeFrom: day.from - 10 * 24 * hour,
  }
): StoreReader {
  return async function* (sql, params, decode) {
    if (sql === issueCoverageSql) {
      yield decode(coverage);
      return;
    }
    const sessions = params.sessions as string[];
    const keys = (params.hosts as string[]).map((host, i) => `${host}/${sessions[i]}`);
    const statement = [...sql.matchAll(/toInt64\((\d+)\) AS hour/g)].map((match) =>
      Number(match[1])
    );
    asked.push(statement);
    for (const { host, sessionId, hour: at, rows } of hours)
      if (keys.includes(`${host}/${sessionId}`) && statement.includes(at))
        for (const [issueKey, attribution, issues, ms] of rows)
          yield decode({
            host,
            sessionId,
            hour: String(at),
            issueKey,
            attribution,
            issues,
            ms: String(ms),
          });
  };
}

/** Runs the split read's refresh step at `cut` (the day, unless given) and publishes its write. */
export async function publishSplit(
  model: Model,
  store: StoreReader,
  cut: { from: number; to: number; observedAt: number; previous: null } = {
    ...day,
    observedAt: day.to + 300_000,
    previous: null,
  }
) {
  const budgetMs = 60_000;
  const steps = await prepareSurfaces(
    model.db,
    surfaceGenerationRead(model.db, "experiment_memberships"),
    [experimentIssueTimeRefresh(store)],
    cut,
    new AbortController().signal,
    budgetMs
  );
  model.db.transaction(() => writeSurfaces(model.db, steps, "g", cut.observedAt, budgetMs))();
}

/**
 * The read model of `sessions` with each hour's work as its parts, covered for a comparison of
 * `forest-exp-a` (its label `ACME/experiment:forest-exp-a`) over the day, with `proofs` delivered
 * proofs in each four hours, and the store's split of `hours` read by the refresh step. Each key of
 * the split is an issue of the project its prefix names, and each ACME key but `unlabelled` carries
 * the label, tied to each session whose split holds it; a session whose split holds none of them is
 * tied to ACME-1, as each member of a label is tied to one of its issues.
 */
export async function provedIssueModel(
  sessions: readonly IssueSession[],
  hours: readonly IssueHour[],
  { proofs = 20, unlabelled = [] }: { proofs?: number; unlabelled?: readonly string[] } = {}
) {
  const model = provedExperimentModel();
  const { db } = model;
  db.run("DELETE FROM experiment_memberships");
  const keys = new Set([
    "ACME-1",
    ...hours.flatMap(({ rows }) => rows.flatMap(([key, , issues]) => [key, ...issues])),
  ]);
  keys.delete("");
  for (const key of keys)
    db.run(
      "INSERT INTO issues (issue_key, project, title, status) VALUES (?, ?, 'An issue', 'todo')",
      [key, key.slice(0, key.indexOf("-"))]
    );
  for (const { host, sessionId, role, memberFrom } of sessions) {
    const labelled = hours
      .filter((entry) => entry.host === host && entry.sessionId === sessionId)
      .flatMap(({ rows }) => rows.map(([key]) => key))
      .filter((key) => key.startsWith("ACME-") && !unlabelled.includes(key));
    const tied = new Set(labelled.length > 0 ? labelled : ["ACME-1"]);
    for (const key of tied)
      db.run("INSERT INTO experiment_label_ties VALUES (?, ?, ?, ?, ?, ?, NULL)", [
        "ACME/experiment:forest-exp-a",
        key,
        host,
        sessionId,
        role,
        memberFrom,
      ]);
  }
  // The writer stamps a data set whose label rows all have their ties.
  db.run("UPDATE generation SET experiment_label_ties_generation_id = id");
  // The store shows its stage visits complete through the day, as an issue weight needs.
  db.run("INSERT INTO coverage VALUES ('stage_visits', NULL, ?1, 'complete', NULL, ?1)", [day.to]);
  const spans = sessionSpans(db, "g");
  const work = new Map<string, { starts: number[]; ends: number[] }>();
  const add = (
    host: string,
    sessionId: string,
    state: string,
    tag: string,
    from: number,
    ms: number
  ) => {
    const key = JSON.stringify([host, sessionId, state, tag]);
    const intervals = work.get(key) ?? { starts: [], ends: [] };
    intervals.starts.push(from);
    intervals.ends.push(from + ms);
    work.set(key, intervals);
  };
  for (const { host, sessionId, role, memberFrom, span, outsideMs } of sessions) {
    for (const [experiment, evidence] of [
      ["forest-exp-a", '["experiment_path"]'],
      ["ACME/experiment:forest-exp-a", '["issue_label"]'],
    ] as const)
      db.run("INSERT INTO experiment_memberships VALUES (?, ?, ?, NULL, ?, ?, NULL, ?)", [
        experiment,
        host,
        sessionId,
        role,
        memberFrom,
        evidence,
      ]);
    db.run(`INSERT INTO ${spans} VALUES (?, ?, ?, ?)`, [host, sessionId, span[0], span[1]]);
    db.run("INSERT INTO session_work_coverage VALUES (?, ?, ?)", [host, sessionId, day.to]);
    if (outsideMs !== undefined)
      add(host, sessionId, "model", current, memberFrom - outsideMs, outsideMs);
  }
  for (const { host, sessionId, hour: at, parts } of hours) {
    const session = sessions.find((s) => s.host === host && s.sessionId === sessionId);
    let from = Math.max(at, session?.memberFrom ?? at, session?.span[0] ?? at);
    parts.forEach((ms, i) => {
      const [state, tag] = partStates[i] ?? ["model", current];
      if (ms > 0) add(host, sessionId, state, tag, from, ms);
      from += ms;
    });
  }
  const row = db.query("INSERT INTO work_hours VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
  for (const [key, { starts, ends }] of work) {
    const [host, sessionId, state, tag] = JSON.parse(key) as string[];
    for (const stored of workHours(starts, ends, 0))
      row.run(
        host ?? "",
        sessionId ?? "",
        stored.hour,
        state ?? "",
        tag ?? "",
        stored.ms,
        stored.slope,
        stored.edges
      );
  }
  prepared(model, experimentSurface, "g", day.to);
  db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  mergesRead(model);
  db.run("UPDATE experiment_merge_reads SET project = 'ACME'");
  prepared(model, mergeFactsSurface("ACME"), "g", day.to + hour);
  let number = 1;
  for (const offset of [0, 4])
    for (let merged = 1; merged <= proofs; merged += 1)
      proofMerged(model, number++, hourAt(offset) + merged * 60_000);
  await publishSplit(model, splitStore(hours));
  return model;
}
