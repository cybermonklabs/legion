import type { PullEvent } from "./contract";
import {
  type CheckObservation,
  type GithubReceipt,
  queueActions,
  type WorkflowJob,
  type WorkflowRun,
} from "./source";

/**
 * One version of a counted unit. It is visible at a cutoff C when `visible <= C` and `until` is
 * null or later than C.
 */
export interface Unit {
  repo: string;
  number: number;
  id: string;
  kind: PullEvent["kind"];
  label: string;
  outcome: string | null;
  native: number | null;
  received: number;
  visible: number;
  until: number | null;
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

/** GitHub workflow statuses of an attempt that has not started. */
const unstarted = new Set(["requested", "queued", "waiting", "pending"]);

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

/** Each review's submission, its approval or change request, and its dismissal. */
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
        // submitted_at belongs to the review, not to the dismissal.
        units.push(unit({ ...row, at: null }, row.number, `dismissal:${row.id}`, "decision"));
        dismissal = true;
      }
    }
  }
  return units;
}

const rank = (version: string) => Number.parseInt(version, 10);

function firstLink(links: Map<number, number>, number: number, at: number) {
  const previous = links.get(number);
  if (previous === undefined || at < previous) links.set(number, at);
}

/**
 * One version per receipt of a workflow attempt or job and linked pull request, in receipt order.
 * A receipt of a lower delivery rank than one already seen is stale, and a version is visible
 * only once its pull request link is.
 */
function versions<T extends WorkflowRun | WorkflowJob>(
  rows: T[],
  links: Map<number, number>,
  id: string,
  kind: (row: T) => Unit["kind"],
  runId: string,
  units: Unit[]
) {
  rows.sort(
    (a, b) =>
      a.receivedAt - b.receivedAt ||
      rank(a.version) - rank(b.version) ||
      a.version.localeCompare(b.version, "en")
  );
  for (const [number, linkedAt] of links) {
    let latest: Unit | undefined;
    let actionRank = -1;
    for (const row of rows) {
      const nextRank = rank(row.version);
      if (nextRank < actionRank) continue;
      actionRank = nextRank;
      const visible = Math.max(linkedAt, row.receivedAt);
      const next = unit(row, number, id, kind(row), visible, runId, row.attempt || null);
      if (latest) {
        if (latest.visible === next.visible) units.pop();
        else latest.until = next.visible;
      }
      units.push(next);
      latest = next;
    }
  }
}

/**
 * Workflow attempts linked to a pull request by the run's explicit pull request list, jobs linked
 * through their attempt or through a check run ID listed on a pull request, and each listed check
 * run, unresolved until its job is visible. `receipt` sees each receipt time per pull request.
 */
export function workflowUnits(
  runs: readonly WorkflowRun[],
  jobs: readonly WorkflowJob[],
  checks: readonly CheckObservation[],
  receipt: (repo: string, number: number, at: number) => void = () => {}
) {
  const units: Unit[] = [];
  const runLinks = new Map<string, Map<number, number>>();
  for (const [key, rows] of group(runs, (row) => `${row.repo}#${row.id}:${row.attempt}`)) {
    const [first] = rows;
    if (!first) continue;
    const { repo, id, attempt } = first;
    const links = new Map<number, number>();
    for (const row of rows)
      for (const number of row.pulls) firstLink(links, number, row.receivedAt);
    runLinks.set(key, links);
    for (const row of rows)
      for (const number of links.keys()) receipt(repo, number, row.receivedAt);
    const kind = (row: WorkflowRun) => (unstarted.has(row.outcome) ? "request" : "attempt");
    versions(rows, links, `attempt:${id}:${attempt}`, kind, id, units);
  }
  const checkLinks = new Map<string, Map<number, number>>();
  for (const row of checks) {
    const key = `${row.repo}#${row.id}`;
    const links = checkLinks.get(key) ?? new Map<number, number>();
    firstLink(links, row.number, row.receivedAt);
    checkLinks.set(key, links);
  }
  const jobVisible = new Map<string, Map<number, number>>();
  for (const [key, rows] of group(jobs, (row) => `${row.repo}#${row.id}`)) {
    const [job] = rows;
    if (!job) continue;
    const { repo, id, runId, attempt } = job;
    const links = new Map(runLinks.get(`${repo}#${runId}:${attempt}`));
    for (const [number, at] of checkLinks.get(key) ?? []) firstLink(links, number, at);
    let first = Number.POSITIVE_INFINITY;
    for (const row of rows) first = Math.min(first, row.receivedAt);
    const visible = new Map<number, number>();
    for (const [number, at] of links) visible.set(number, Math.max(first, at));
    jobVisible.set(key, visible);
    for (const row of rows)
      for (const number of links.keys()) receipt(repo, number, row.receivedAt);
    versions(rows, links, `job:${id}`, () => "job", runId, units);
  }
  for (const row of checks) {
    receipt(row.repo, row.number, row.receivedAt);
    const known = jobVisible.get(`${row.repo}#${row.id}`)?.get(row.number) ?? null;
    if (known !== null && row.receivedAt >= known) continue;
    const check = unit({ ...row, at: null }, row.number, `check:${row.id}`, "unresolved");
    check.until = known;
    units.push(check);
  }
  return units;
}

/** The GitHub page of a unit's source record. */
export function unitUrl(unit: Unit) {
  const site = `https://github.com/${unit.repo}`;
  const native = unit.id.slice(unit.id.lastIndexOf(":") + 1);
  switch (unit.kind) {
    case "review":
    case "decision":
      return `${site}/pull/${unit.number}#pullrequestreview-${native}`;
    case "attempt":
    case "request":
      return `${site}/actions/runs/${unit.runId}/attempts/${unit.attempt}`;
    case "job":
      return `${site}/actions/runs/${unit.runId}/job/${native}`;
    case "unresolved":
      return `${site}/runs/${native}`;
  }
}
