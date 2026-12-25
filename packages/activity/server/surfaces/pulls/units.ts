import { type PullEvent, unstartedStatuses } from "./contract";
import {
  type CheckObservation,
  type GithubReceipt,
  queueActions,
  type WorkflowJob,
  type WorkflowRun,
} from "./source";

/**
 * One version of a counted unit. It is visible at a cutoff C when `visible <= C` and `until` is
 * null or later than C. A workflow attempt or job with `unknownFrom` is also there, with its state
 * unknown, at a cutoff C with `unknownFrom <= C < visible`: the store keeps only its newest row.
 */
export interface Unit {
  repo: string;
  number: number;
  id: string;
  kind: Exclude<PullEvent["kind"], "attempt_unknown" | "job_unknown">;
  label: string;
  outcome: string | null;
  native: number | null;
  received: number;
  visible: number;
  until: number | null;
  unknownFrom: number | null;
  revision: string | null;
  runId: string | null;
  attempt: number | null;
}

export interface Snapshot {
  repo: string;
  number: number;
  id: string;
  title: string | null;
  search: string;
  state: string;
  updated: number | null;
  merged: number | null;
  received: number;
  head: string | null;
}

/** A merge queue or auto-merge action on a pull request, from its GitHub delivery. */
export interface QueueReceipt {
  repo: string;
  number: number;
  id: string;
  action: (typeof queueActions)[number];
  reason: string;
  native: number | null;
  received: number;
}

type Receipt = Pick<GithubReceipt, "repo" | "label" | "outcome" | "revision" | "at" | "receivedAt">;

export const pullKey = (repo: string, number: number) => `${repo}#${number}`;

/** The key of a workflow attempt in its repository. */
export const attemptKey = (repo: string, run: string, attempt: number) =>
  `${repo}#${run}:${attempt}`;

const unstarted: ReadonlySet<string> = new Set(unstartedStatuses);

function group<T>(rows: readonly T[], key: (row: T) => string) {
  const groups = new Map<string, T[]>();
  for (const row of rows) {
    const k = key(row);
    const values = groups.get(k);
    if (values) values.push(row);
    else groups.set(k, [row]);
  }
  return groups;
}

function unit(
  row: Receipt,
  number: number,
  id: string,
  kind: Unit["kind"],
  visible = row.receivedAt,
  runId: string | null = null,
  attempt: number | null = null
): Unit {
  return {
    repo: row.repo,
    number,
    id,
    kind,
    label: row.label,
    outcome: row.outcome || null,
    native: row.at,
    received: row.receivedAt,
    visible,
    until: null,
    unknownFrom: null,
    revision: row.revision || null,
    runId,
    attempt,
  };
}

export function snapshot(row: GithubReceipt): Snapshot {
  const title = row.label || null;
  return {
    repo: row.repo,
    number: row.number,
    id: row.id,
    title,
    search: `${row.repo}#${row.number} ${title ?? ""}`.toLowerCase(),
    state: row.outcome,
    updated: row.at,
    merged: row.mergedAt,
    received: row.receivedAt,
    head: row.revision || null,
  };
}

const isQueueAction = (action: string): action is QueueReceipt["action"] =>
  (queueActions as readonly string[]).includes(action);

/** The queue action a pull request delivery records, or null when it records none. */
export function queueReceipt(row: GithubReceipt): QueueReceipt | null {
  if (row.kind !== "pr" || !isQueueAction(row.action)) return null;
  return {
    repo: row.repo,
    number: row.number,
    id: row.id,
    action: row.action,
    reason: row.reason,
    native: row.at,
    received: row.receivedAt,
  };
}

/**
 * Each review's submission, its approval or change request, and its dismissal. A dismissal has no
 * native time: the `submitted_at` of its delivery is the review's.
 */
export function reviewUnits(rows: readonly GithubReceipt[]) {
  const units: Unit[] = [];
  for (const versions of group(
    rows,
    (row) => `${pullKey(row.repo, row.number)}:${row.id}`
  ).values()) {
    versions.sort((a, b) => a.receivedAt - b.receivedAt || a.action.localeCompare(b.action, "en"));
    let submission = false;
    let disposition = false;
    let dismissal = false;
    for (const row of versions) {
      if (!submission && (row.at !== null || row.action === "submitted")) {
        const submitted = row.outcome === "dismissed" ? { ...row, outcome: "" } : row;
        units.push(unit(submitted, row.number, `review:${row.id}`, "review"));
        submission = true;
      }
      if (!disposition && (row.outcome === "approved" || row.outcome === "changes_requested")) {
        units.push(unit(row, row.number, `decision:${row.id}`, "decision"));
        disposition = true;
      }
      if (!dismissal && row.outcome === "dismissed") {
        units.push(unit({ ...row, at: null }, row.number, `dismissal:${row.id}`, "decision"));
        dismissal = true;
      }
    }
  }
  return units;
}

function unknownSince(start: number | null, linkedAt: number, visible: number) {
  if (start === null) return null;
  const since = Math.max(start, linkedAt);
  return since < visible ? since : null;
}

/**
 * Units of the one row the store kept for each workflow attempt and job. An attempt is linked to
 * the pull requests of its run link (`runs` in `source.ts`), from its start, or from the receipt
 * of the head record that links it when that is later; a job through its attempt, from the same
 * time, or through a check run with its ID on a pull request from that check's first receipt. A
 * listed check run is unresolved until its job is known, with its state or as unknown. `receipt`
 * sees each receipt time per pull request.
 */
export function workflowUnits(
  runs: readonly WorkflowRun[],
  jobs: readonly WorkflowJob[],
  checks: readonly CheckObservation[],
  receipt: (repo: string, number: number, at: number) => void = () => {}
) {
  const units: Unit[] = [];
  const runLinks = new Map<string, Map<number, number>>();
  for (const run of runs) {
    const linkedAt = run.linkedAt ?? Number.NEGATIVE_INFINITY;
    const numbers = new Map(run.pulls.map((number) => [number, linkedAt]));
    runLinks.set(attemptKey(run.repo, run.id, run.attempt), numbers);
    const kind = unstarted.has(run.outcome) ? "request" : "attempt";
    const visible = Math.max(linkedAt, run.receivedAt);
    for (const number of numbers.keys()) {
      receipt(run.repo, number, run.receivedAt);
      const id = `attempt:${run.id}:${run.attempt}`;
      const version = unit(run, number, id, kind, visible, run.id, run.attempt || null);
      if (kind === "attempt") version.unknownFrom = unknownSince(run.start, linkedAt, visible);
      units.push(version);
    }
  }
  const listed = new Map<string, CheckObservation[]>();
  for (const row of checks) {
    receipt(row.repo, row.number, row.receivedAt);
    const key = `${row.repo}#${row.id}`;
    const rows = listed.get(key);
    if (rows) rows.push(row);
    else listed.set(key, [row]);
  }
  const unresolved = (row: CheckObservation, until: number | null) => {
    if (until !== null && row.receivedAt >= until) return;
    const check = unit({ ...row, at: null }, row.number, `check:${row.id}`, "unresolved");
    check.until = until;
    units.push(check);
  };
  for (const job of jobs) {
    const key = `${job.repo}#${job.id}`;
    const rows = listed.get(key) ?? [];
    listed.delete(key);
    const links: [number: number, linkedAt: number][] = [];
    for (const link of runLinks.get(attemptKey(job.repo, job.runId, job.attempt)) ?? [])
      links.push(link);
    for (const row of rows) {
      const link = links.find(([number]) => number === row.number);
      if (!link) links.push([row.number, row.receivedAt]);
      else if (row.receivedAt < link[1]) link[1] = row.receivedAt;
    }
    for (const [number, linkedAt] of links) {
      receipt(job.repo, number, job.receivedAt);
      const visible = Math.max(linkedAt, job.receivedAt);
      const version = unit(
        job,
        number,
        `job:${job.id}`,
        "job",
        visible,
        job.runId,
        job.attempt || null
      );
      if (!unstarted.has(job.outcome))
        version.unknownFrom = unknownSince(job.start, linkedAt, visible);
      units.push(version);
      for (const row of rows)
        if (row.number === number) unresolved(row, version.unknownFrom ?? visible);
    }
  }
  for (const rows of listed.values()) for (const row of rows) unresolved(row, null);
  return units;
}

/**
 * What names a unit's GitHub page: its pull request, event ID and kind, run and attempt. A queue
 * action has no page of its own, so it links to its pull request's page.
 */
export type UnitLink = Pick<Unit, "repo" | "number" | "id" | "runId" | "attempt"> & {
  kind: PullEvent["kind"];
};

/** The GitHub page of a unit's source record. */
export function unitUrl(unit: UnitLink) {
  const site = `https://github.com/${unit.repo}`;
  const native = unit.id.slice(unit.id.lastIndexOf(":") + 1);
  switch (unit.kind) {
    case "review":
    case "decision":
      return `${site}/pull/${unit.number}#pullrequestreview-${native}`;
    case "attempt":
    case "attempt_unknown":
    case "request":
      return `${site}/actions/runs/${unit.runId}/attempts/${unit.attempt}`;
    case "job":
    case "job_unknown":
      return `${site}/actions/runs/${unit.runId}/job/${native}`;
    case "unresolved":
      return `${site}/runs/${native}`;
    case "queue":
      return `${site}/pull/${unit.number}`;
  }
}
