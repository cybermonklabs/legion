import type { RefreshStep } from "../../model";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import { preparePulls } from "./schema";
import {
  type CheckObservation,
  type Credit,
  decode,
  type GithubReceipt,
  queries,
  type WorkflowJob,
  type WorkflowRun,
} from "./source";
import {
  pullKey,
  type QueueReceipt,
  queueReceipt,
  reviewUnits,
  type Snapshot,
  snapshot,
  type Unit,
  unitUrl,
  workflowUnits,
} from "./units";

const executionSeconds = 120;

/**
 * A full refresh reads the receipts in this many partitions of the credited pull requests, so
 * each receipt query over the 192-hour window stays under half of the store's 1.5 GB per-query
 * memory limit. With one partition the check runs query exceeds that limit.
 */
const parts = 4;

/**
 * A receipt written this long before the last observation time may still have been invisible to
 * that refresh's read, through insert buffering and replication.
 */
const overlapMs = 15 * 60_000;

/** A full refresh repairs anything the incremental reads missed at least this often. */
const fullEveryMs = 6 * 3_600_000;

/** The most pull requests an incremental refresh sends to the store as one bound list. */
const listLimit = 512;

/** A credited pull request with the census terminal state `preparePulls` reads for it. */
type Census = { repo: string; number: number; terminal: string };

/** What the last written refresh holds, so the next refresh knows what it must recompute. */
interface Prepared {
  generation: string;
  observedAt: number;
  from: number;
  fullAt: number;
  census: Map<string, Census>;
  earliest: Map<string, number>;
}

interface Collected {
  snapshots: Snapshot[];
  queue: QueueReceipt[];
  units: Unit[];
  earliest: Map<string, number>;
}

function census(credits: readonly Credit[], observedAt: number) {
  type Terminal = { repo: string; number: number; state: string | null; at: number | null };
  const pulls = new Map<string, Terminal>();
  for (const { repo, number, terminal, terminalAt } of credits) {
    const key = pullKey(repo, number);
    const pull = pulls.get(key) ?? { repo, number, state: null, at: null };
    // preparePulls reads the largest state and the latest time over a pull request's credits.
    if (terminal !== null && (pull.state === null || terminal > pull.state)) pull.state = terminal;
    if (terminalAt !== null && (pull.at === null || terminalAt > pull.at)) pull.at = terminalAt;
    pulls.set(key, pull);
  }
  const result = new Map<string, Census>();
  for (const [key, { repo, number, state, at }] of pulls) {
    const shown = state !== null && at !== null && at <= observedAt;
    result.set(key, { repo, number, terminal: `${state}:${at}:${shown}` });
  }
  return result;
}

function interner() {
  const strings = new Map<string, string>();
  return (value: string) => {
    const kept = strings.get(value);
    if (kept !== undefined) return kept;
    strings.set(value, value);
    return value;
  };
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  let last: Prepared | undefined;

  async function collect(
    selection: typeof queries.partition,
    params: Params,
    credited: Map<string, Census>,
    from: number,
    into: Collected,
    intern: (value: string) => string,
    signal: AbortSignal
  ) {
    const isCredited = (repo: string, number: number) => credited.has(pullKey(repo, number));
    const receipt = (repo: string, number: number, at: number) => {
      if (at < from) return;
      const key = pullKey(repo, number);
      const earliest = into.earliest.get(key);
      if (earliest === undefined || at < earliest) into.earliest.set(key, at);
    };
    const read = <T>(sql: string, decoder: (raw: unknown) => T) =>
      store(sql, params, decoder, signal, executionSeconds);
    const reviews: GithubReceipt[] = [];
    for await (const row of read(selection.github, decode.github)) {
      if (!isCredited(row.repo, row.number)) continue;
      receipt(row.repo, row.number, row.receivedAt);
      if (row.kind === "review") reviews.push(row);
      else {
        into.snapshots.push({ ...snapshot(row), repo: intern(row.repo) });
        const queued = queueReceipt(row);
        if (queued)
          into.queue.push({ ...queued, repo: intern(queued.repo), reason: intern(queued.reason) });
      }
    }
    const runs: WorkflowRun[] = [];
    for await (const row of read(selection.runs, decode.runs))
      runs.push({ ...row, pulls: row.pulls.filter((number) => isCredited(row.repo, number)) });
    const checks: CheckObservation[] = [];
    for await (const row of read(selection.checks, decode.checks))
      if (isCredited(row.repo, row.number)) checks.push(row);
    const jobs: WorkflowJob[] = [];
    for await (const row of read(selection.jobs, decode.jobs)) jobs.push(row);
    for (const unit of [...reviewUnits(reviews), ...workflowUnits(runs, jobs, checks, receipt)]) {
      unit.repo = intern(unit.repo);
      unit.label = intern(unit.label);
      if (unit.outcome !== null) unit.outcome = intern(unit.outcome);
      if (unit.revision !== null) unit.revision = intern(unit.revision);
      if (unit.runId !== null) unit.runId = intern(unit.runId);
      into.units.push(unit);
    }
  }

  /** The pull requests to recompute and to remove, or null when the refresh must be full. */
  async function changes(
    previous: Prepared,
    cut: ReadCut,
    observedAt: number,
    credited: Map<string, Census>,
    signal: AbortSignal
  ) {
    const changed = new Set<string>();
    const params = { since: previous.observedAt - overlapMs, from: cut.from, observedAt };
    for await (const row of store(
      queries.changed,
      params,
      decode.changed,
      signal,
      executionSeconds
    ))
      changed.add(pullKey(row.repo, row.number));
    for (const [key, record] of credited)
      if (previous.census.get(key)?.terminal !== record.terminal) changed.add(key);
    for (const [key, at] of previous.earliest) if (at < cut.from) changed.add(key);
    const recompute: Census[] = [];
    for (const key of changed) {
      const record = credited.get(key);
      if (record) recompute.push(record);
    }
    if (recompute.length > listLimit) return null;
    const removed = [...previous.census]
      .filter(([key]) => !credited.has(key))
      .map(([, record]) => record);
    return { previous, recompute, removed };
  }

  return [
    {
      async prepare(cut, signal) {
        const observedAt = cut.observedAt ?? cut.to;
        const credits: Credit[] = [];
        for await (const row of store(
          queries.credits,
          {},
          decode.credits,
          signal,
          executionSeconds
        ))
          credits.push(row);
        const captured = Date.now();
        const credited = census(credits, observedAt);
        const plan =
          last !== undefined &&
          cut.previous === last.observedAt &&
          cut.from >= last.from &&
          observedAt - last.fullAt < fullEveryMs
            ? await changes(last, cut, observedAt, credited, signal)
            : null;
        const intern = interner();
        const collected: Collected = { snapshots: [], queue: [], units: [], earliest: new Map() };
        if (plan === null) {
          for (let part = 0; part < parts; part++) {
            const params = { parts, part, from: cut.from, observedAt };
            await collect(queries.partition, params, credited, cut.from, collected, intern, signal);
          }
        } else if (plan.recompute.length > 0) {
          const params = {
            repos: plan.recompute.map(({ repo }) => repo),
            numbers: plan.recompute.map(({ number }) => number),
            from: cut.from,
            observedAt,
          };
          await collect(queries.listed, params, credited, cut.from, collected, intern, signal);
        }
        const touched = plan ? [...plan.recompute, ...plan.removed] : [];
        const earliest = new Map(plan?.previous.earliest);
        for (const { repo, number } of touched) earliest.delete(pullKey(repo, number));
        for (const [key, at] of collected.earliest) earliest.set(key, at);
        const next = {
          observedAt,
          from: cut.from,
          fullAt: plan?.previous.fullAt ?? observedAt,
          census: credited,
          earliest,
        };
        return (db, generation) => {
          if (plan) {
            const current = db
              .query<{ generation: string }, []>("SELECT generation FROM pulls_cut")
              .get();
            if (current?.generation !== plan.previous.generation) {
              last = undefined;
              throw new Error(
                "The Pulls tables do not hold the generation this refresh builds on."
              );
            }
          }
          db.run("DELETE FROM pulls_credit");
          const credit = db.query("INSERT OR IGNORE INTO pulls_credit VALUES (?, ?, ?, ?, ?, ?)");
          for (const row of credits)
            credit.run(
              row.repo,
              row.number,
              row.issueKey,
              row.project,
              row.terminal,
              row.terminalAt
            );
          if (plan) {
            const snapshots = db.query("DELETE FROM pulls_snapshot WHERE repo = ? AND number = ?");
            const actions = db.query("DELETE FROM pulls_queue WHERE repo = ? AND number = ?");
            const events = db.query("DELETE FROM pulls_event WHERE repo = ? AND number = ?");
            for (const { repo, number } of touched) {
              snapshots.run(repo, number);
              actions.run(repo, number);
              events.run(repo, number);
            }
          } else {
            db.run("DELETE FROM pulls_snapshot");
            db.run("DELETE FROM pulls_queue");
            db.run("DELETE FROM pulls_event");
          }
          const snapshot = db.query(
            "INSERT OR IGNORE INTO pulls_snapshot VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)"
          );
          for (const row of collected.snapshots)
            snapshot.run(
              row.repo,
              row.number,
              row.id,
              row.title,
              row.search,
              row.state,
              row.updated,
              row.received,
              row.head
            );
          const queue = db.query("INSERT OR IGNORE INTO pulls_queue VALUES (?, ?, ?, ?, ?, ?, ?)");
          for (const row of collected.queue)
            queue.run(
              row.repo,
              row.number,
              row.id,
              row.action,
              row.reason,
              row.native,
              row.received
            );
          const event = db.query(
            "INSERT OR REPLACE INTO pulls_event VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
          );
          for (const row of collected.units)
            event.run(
              row.repo,
              row.number,
              row.id,
              row.kind,
              row.label,
              row.outcome,
              row.native,
              row.received,
              row.visible,
              row.until,
              row.revision,
              unitUrl(row),
              row.runId,
              row.attempt
            );
          preparePulls(
            db,
            { generation, captured, to: cut.to, observedAt },
            plan ? touched : "all"
          );
          last = { ...next, generation };
          return undefined;
        };
      },
    },
  ];
}
