import type { Database, SQLQueryBindings } from "bun:sqlite";
import type { PartialWrite, RefreshStep, SurfaceStepContext, WriteGeneration } from "../../model";
import type { HistoryPart, MergedPullCredit } from "../../model/surface-steps";
import { unavailableReplicaStatus, withReplicaScope } from "../../sources/replica";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import { preparePulls, pullsSurface } from "./schema";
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
  attemptKey,
  pullKey,
  type QueueReceipt,
  queueReceipt,
  reviewUnits,
  type Snapshot,
  snapshot,
  type Unit,
  workflowUnits,
} from "./units";

const executionSeconds = 120;
const overlapMs = 15 * 60_000;
const dayMs = 86_400_000;
const marginMs = 10_000;
const smallestRead = 200;
const readMs = 3_000;
const readMsPerPull = 5;
const unitsPerPull = 350;
const writeBaseMs = 2_000;
const writeMsPerUnit = 0.015;
const writeMsPerPull = 1;
const historyWriteMs = 3_000;
const historyFirstPulls = 400;
const historyLeastPulls = 50;
const historyLearnUnits = 10_000;

/**
 * The most rows one statement of a Pulls write inserts: a `pulls_event` row binds 15 values, and
 * SQLite's default limit is 32,766 bound values per statement. A statement of many rows meets its
 * conflict rule row by row in their order, so a later row replaces or yields to an earlier one.
 */
export const rowsPerStatement = Math.floor(32_766 / 15);

type Census = { repo: string; number: number; terminal: string };

interface Collected {
  snapshots: Snapshot[];
  queue: QueueReceipt[];
  units: Unit[];
  earliest: Map<string, number>;
  attempts: Map<string, Set<string>>;
}

function census(credits: readonly Credit[], observedAt: number) {
  type Terminal = { repo: string; number: number; state: string | null; at: number | null };
  const pulls = new Map<string, Terminal>();
  for (const { repo, number, terminal, terminalAt } of credits) {
    const key = pullKey(repo, number);
    const pull = pulls.get(key) ?? { repo, number, state: null, at: null };
    if (terminal !== null && pull.state !== "merged") pull.state = terminal;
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

function mergedPullCredits(credits: readonly Credit[]): readonly MergedPullCredit[] {
  const seen = new Set<string>();
  const merged = new Map<string, MergedPullCredit>();
  for (const { issueKey, repo, number, terminal } of credits) {
    const pull = pullKey(repo, number);
    const credit = `${issueKey}\u0000${pull}`;
    if (seen.has(credit)) continue;
    seen.add(credit);
    if (terminal === "merged") merged.set(pull, { repo, number });
  }
  return [...merged.values()];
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

const text = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

const byReceipt = (a: Snapshot | QueueReceipt, b: Snapshot | QueueReceipt) =>
  text(a.repo, b.repo) || a.number - b.number || a.received - b.received || text(a.id, b.id);

const withinPull = (a: Unit, b: Unit) =>
  Number(a.native === null) - Number(b.native === null) ||
  (b.native ?? b.received) - (a.native ?? a.received) ||
  text(a.id, b.id) ||
  a.visible - b.visible;

function inEventKeyOrder(units: readonly Unit[]) {
  const pulls = new Map<string, Map<number, Unit[]>>();
  for (const unit of units) {
    let numbers = pulls.get(unit.repo);
    if (!numbers) {
      numbers = new Map();
      pulls.set(unit.repo, numbers);
    }
    const rows = numbers.get(unit.number);
    if (rows) rows.push(unit);
    else numbers.set(unit.number, [unit]);
  }
  const ordered: Unit[] = [];
  for (const repo of [...pulls.keys()].sort(text)) {
    const numbers = pulls.get(repo) ?? new Map<number, Unit[]>();
    for (const number of [...numbers.keys()].sort((a, b) => a - b))
      for (const unit of (numbers.get(number) ?? []).sort(withinPull)) ordered.push(unit);
  }
  return ordered;
}

async function together(
  signal: AbortSignal,
  tasks: readonly ((signal: AbortSignal) => Promise<void>)[]
) {
  const shared = new AbortController();
  const stop = () => shared.abort(signal.reason);
  signal.addEventListener("abort", stop, { once: true });
  try {
    await Promise.all(
      tasks.map(async (task) => {
        try {
          await task(shared.signal);
        } catch (error) {
          shared.abort(error);
          throw error;
        }
      })
    );
  } finally {
    signal.removeEventListener("abort", stop);
  }
  signal.throwIfAborted();
}

async function* named<T>(name: string, rows: AsyncIterable<T>, signal: AbortSignal) {
  try {
    yield* rows;
  } catch (cause) {
    if (!signal.aborted) console.error(`Activity's Pulls ${name} read failed.`);
    throw cause;
  }
}

const dayStart = (time: number) => Math.floor(time / dayMs) * dayMs;

function repairDay(
  loaded: ReadonlyMap<string, { windowFrom: number }>,
  newest: ReadonlyMap<string, number | null>,
  eligible: (key: string) => boolean
) {
  let oldestLoad = Number.POSITIVE_INFINITY;
  for (const [key, { windowFrom }] of loaded)
    if (eligible(key)) oldestLoad = Math.min(oldestLoad, windowFrom);
  const dayOf = (key: string) => {
    const at = newest.get(key) ?? null;
    return at === null ? Number.NEGATIVE_INFINITY : dayStart(at);
  };
  const group = [...loaded]
    .filter(([key, { windowFrom }]) => windowFrom === oldestLoad && eligible(key))
    .map(([key]) => key);
  const day = group.reduce((latest, key) => Math.max(latest, dayOf(key)), Number.NEGATIVE_INFINITY);
  return group.filter((key) => dayOf(key) === day);
}

function creditCensus(db: Database, observedAt: number) {
  const credits = db
    .query<
      { repo: string; number: number; terminal: Credit["terminal"]; terminalAt: number | null },
      []
    >("SELECT repo, number, terminal, terminal_at AS terminalAt FROM pulls_credit")
    .all()
    .map((row) => ({ ...row, issueKey: "", project: "" }));
  return census(credits, observedAt);
}

function loadedPulls(db: Database) {
  const loaded = new Map<string, { windowFrom: number; earliest: number | null }>();
  for (const row of db
    .query<{ repo: string; number: number; windowFrom: number; earliest: number | null }, []>(
      "SELECT repo, number, window_from AS windowFrom, earliest FROM pulls_load"
    )
    .all())
    loaded.set(pullKey(row.repo, row.number), {
      windowFrom: row.windowFrom,
      earliest: row.earliest,
    });
  return loaded;
}

function keptState(db: Database, observedAt: number) {
  const attempts = new Map<string, string[]>();
  for (const row of db
    .query<{ repo: string; number: number; runId: string; attempt: number }, []>(
      "SELECT DISTINCT repo, number, run_id AS runId, attempt FROM pulls_event WHERE kind IN ('attempt', 'request')"
    )
    .all()) {
    const key = pullKey(row.repo, row.number);
    const keys = attempts.get(key) ?? [];
    keys.push(attemptKey(row.repo, row.runId, row.attempt));
    attempts.set(key, keys);
  }
  return { census: creditCensus(db, observedAt), loaded: loadedPulls(db), attempts };
}

const keyParts = (key: string) => {
  const split = key.lastIndexOf("#");
  return { repo: key.slice(0, split), number: Number(key.slice(split + 1)) };
};

function rowsByPull(collected: Collected) {
  const each = new Map<string, number>();
  for (const unit of collected.units) {
    const key = pullKey(unit.repo, unit.number);
    each.set(key, (each.get(key) ?? 0) + 1);
  }
  return each;
}

function prefixWithin(
  part: readonly string[],
  each: ReadonlyMap<string, number>,
  newestOf: (key: string) => number,
  units: number
) {
  let end = 0;
  let total = 0;
  while (end < part.length) {
    const next = total + (each.get(part[end] ?? "") ?? 0);
    if (end > 0 && next > units) break;
    total = next;
    end++;
  }
  while (end < part.length && newestOf(part[end] ?? "") === newestOf(part[end - 1] ?? "")) end++;
  return end;
}

function onlyPulls(collected: Collected, kept: ReadonlySet<string>) {
  const keep = (row: { repo: string; number: number }) => kept.has(pullKey(row.repo, row.number));
  collected.units = collected.units.filter(keep);
  collected.snapshots = collected.snapshots.filter(keep);
  collected.queue = collected.queue.filter(keep);
  for (const key of [...collected.earliest.keys()])
    if (!kept.has(key)) collected.earliest.delete(key);
  for (const key of [...collected.attempts.keys()])
    if (!kept.has(key)) collected.attempts.delete(key);
}

function behindPulls(db: Database) {
  const behind = new Map<string, number>();
  for (const row of db
    .query<{ repo: string; number: number; changedAt: number }, []>(
      "SELECT repo, number, changed_at AS changedAt FROM pulls_behind"
    )
    .all())
    behind.set(pullKey(row.repo, row.number), row.changedAt);
  return behind;
}

/** The cutoff at which the model keeps each credited pull request's newest receipt, or null. */
function newestCut(db: Database) {
  return (
    db
      .query<{ observedAt: number }, []>(
        "SELECT observed_at AS observedAt FROM pulls_newest_cut WHERE includes_checked_jobs = 1"
      )
      .get()?.observedAt ?? null
  );
}

function keptNewest(db: Database) {
  const newest = new Map<string, number | null>();
  for (const row of db
    .query<{ repo: string; number: number; newest: number | null }, []>(
      "SELECT repo, number, newest FROM pulls_newest"
    )
    .all())
    newest.set(pullKey(row.repo, row.number), row.newest);
  return newest;
}

function writeNewest(db: Database, observedAt: number, newest: ReadonlyMap<string, number | null>) {
  db.run("DELETE FROM pulls_newest");
  db.run("DELETE FROM pulls_newest_cut");
  const insert = db.query("INSERT INTO pulls_newest (repo, number, newest) VALUES (?, ?, ?)");
  for (const [key, value] of newest) {
    const { repo, number } = keyParts(key);
    insert.run(repo, number, value);
  }
  db.run(
    "INSERT INTO pulls_newest_cut (singleton, observed_at, includes_checked_jobs) VALUES (1, ?, 1)",
    [observedAt]
  );
}

function writeBehind(
  db: Database,
  cleared: readonly string[],
  behind: ReadonlyMap<string, number>
) {
  const clear = db.query("DELETE FROM pulls_behind WHERE repo = ? AND number = ?");
  for (const key of cleared) {
    const { repo, number } = keyParts(key);
    clear.run(repo, number);
  }
  const mark = db.query(`INSERT INTO pulls_behind (repo, number, changed_at) VALUES (?, ?, ?)
    ON CONFLICT (repo, number) DO UPDATE SET changed_at = min(changed_at, excluded.changed_at)`);
  for (const [key, changedAt] of behind) {
    const { repo, number } = keyParts(key);
    mark.run(repo, number, changedAt);
  }
}

function insertRows(db: Database, insert: string, rows: readonly SQLQueryBindings[][]) {
  const [first] = rows;
  if (!first) return;
  const tuple = `(${first.map(() => "?").join(", ")})`;
  const values = (count: number) => `${insert} VALUES ${Array(count).fill(tuple).join(", ")}`;
  const whole = rows.length >= rowsPerStatement ? db.query(values(rowsPerStatement)) : null;
  for (let start = 0; start < rows.length; start += rowsPerStatement) {
    const part = rows.slice(start, start + rowsPerStatement);
    if (whole && part.length === rowsPerStatement) whole.run(...part.flat());
    else {
      const rest = db.prepare(values(part.length));
      rest.run(...part.flat());
      rest.finalize();
    }
  }
}

function writeLoaded(
  db: Database,
  collected: Collected,
  loaded: readonly string[],
  marked: readonly string[],
  touched: readonly string[],
  credited: ReadonlyMap<string, Census>,
  windowFrom: number
) {
  collected.snapshots.sort(byReceipt);
  collected.queue.sort(byReceipt);
  const units = inEventKeyOrder(collected.units);
  if (touched.length > 0) {
    const pulls = JSON.stringify(touched.map(keyParts).map(({ repo, number }) => [repo, number]));
    for (const table of ["pulls_snapshot", "pulls_queue", "pulls_event", "pulls_load"])
      db.query(
        `DELETE FROM ${table} WHERE (repo, number) IN (SELECT value ->> 0, value ->> 1 FROM json_each(?))`
      ).run(pulls);
  }
  insertRows(
    db,
    `INSERT OR IGNORE INTO pulls_snapshot
    (repo, number, received, id, updated, merged_at, state, head_sha, title, search)`,
    collected.snapshots.map((row) => [
      row.repo,
      row.number,
      row.received,
      row.id,
      row.updated,
      row.merged,
      row.state,
      row.head,
      row.title,
      row.search,
    ])
  );
  insertRows(
    db,
    "INSERT OR IGNORE INTO pulls_queue (repo, number, received, id, action, reason, native)",
    collected.queue.map((row) => [
      row.repo,
      row.number,
      row.received,
      row.id,
      row.action,
      row.reason,
      row.native,
    ])
  );
  insertRows(
    db,
    `INSERT OR REPLACE INTO pulls_event
    (repo, number, undated, timeline, id, visible, received, until, unknown_from, kind,
      label, outcome, revision, run_id, attempt)`,
    units.map((row) => [
      row.repo,
      row.number,
      row.native === null ? 1 : 0,
      row.native ?? row.received,
      row.id,
      row.visible,
      row.received,
      row.until,
      row.unknownFrom,
      row.kind,
      row.label,
      row.outcome,
      row.revision,
      row.runId,
      row.attempt,
    ])
  );
  const load = db.query(`INSERT OR REPLACE INTO pulls_load (repo, number, window_from, earliest)
    VALUES (?, ?, ?, ?)`);
  for (const key of loaded) {
    const pull = credited.get(key);
    if (pull) load.run(pull.repo, pull.number, windowFrom, collected.earliest.get(key) ?? null);
  }
  for (const key of marked) {
    const pull = credited.get(key);
    if (pull) load.run(pull.repo, pull.number, windowFrom, null);
  }
}

/**
 * The most pull requests one store read lists, the most one history part reads and the most rows
 * it writes (by default both follow the write time), and the clock the step reads its budgets by.
 */
export interface PullsStepOptions {
  pullsPerRead?: number;
  historyPulls?: number;
  historyUnits?: number;
  now?: () => number;
}

/**
 * The Pulls refresh step. Each refresh reads the credit census and the newest receipt of each
 * credited pull request, and reads again within the budget, newest receipt first, the loaded pull
 * requests changed since the step's last kept preparation and those recorded as behind. One that
 * does not fit keeps its last rows and is recorded as behind (`pulls_behind`). Once every
 * credited pull request is loaded and none is behind, it also re-reads, within the budget, those
 * loaded longest ago whose newest receipt is on the latest day among them. Its write is complete
 * from just after the newest receipt of a pull request not loaded, and stays partial, after the
 * window start, while a pull request is behind or not loaded, so that the next wait runs.
 *
 * Its history step, in the writer's wait, first reads again the pull requests behind, then loads
 * the pull requests not loaded yet, newest receipt first, one part at a time, each sized so that
 * its write takes a few seconds.
 */
export function pullsStep(
  store: StoreReader,
  { pullsPerRead = 2_000, historyPulls, historyUnits, now = Date.now }: PullsStepOptions = {}
): RefreshStep {
  const read = <T>(
    name: string,
    sql: string,
    params: Params,
    decoder: (raw: unknown) => T,
    signal: AbortSignal
  ) => named(name, store(sql, params, decoder, signal, executionSeconds), signal);
  let newestRead: { observedAt: number; newest: Map<string, number | null> } | undefined;
  let partPulls = historyPulls ?? historyFirstPulls;
  let historySlowdown = 1;
  let historyMsPerUnit = writeMsPerUnit;

  /**
   * Each credited pull request's newest receipt at `observedAt`: from this process's last read or
   * the model's kept map when either is at that cutoff; else, given the pull requests changed since
   * the kept map's cutoff (`update`), the kept value of each one unchanged and a read of the rest;
   * else a read of every credited pull request.
   */
  async function readNewest(
    observedAt: number,
    signal: AbortSignal,
    db: Database,
    update?: { since: number; changed: ReadonlySet<string>; credited: ReadonlyMap<string, Census> },
    fresh = false
  ) {
    if (!fresh && newestRead?.observedAt === observedAt) return newestRead.newest;
    const cut = fresh ? null : newestCut(db);
    let newest: Map<string, number | null>;
    if (cut === observedAt) newest = keptNewest(db);
    else if (update && cut === update.since) {
      const kept = keptNewest(db);
      newest = new Map();
      const stale: string[] = [];
      for (const key of update.credited.keys()) {
        const value = kept.get(key);
        if (value === undefined || update.changed.has(key)) stale.push(key);
        else newest.set(key, value);
      }
      for (let start = 0; start < stale.length; start += pullsPerRead) {
        const part = stale.slice(start, start + pullsPerRead).map(keyParts);
        const params = {
          observedAt,
          repos: part.map(({ repo }) => repo),
          numbers: part.map(({ number }) => number),
        };
        for await (const row of read("newest", queries.newestListed, params, decode.newest, signal))
          newest.set(pullKey(row.repo, row.number), row.newest);
      }
    } else {
      newest = new Map();
      for await (const row of read("newest", queries.newest, { observedAt }, decode.newest, signal))
        newest.set(pullKey(row.repo, row.number), row.newest);
    }
    newestRead = { observedAt, newest };
    return newest;
  }

  const byNewest = (newest: ReadonlyMap<string, number | null>) => {
    const newestOf = (key: string) => newest.get(key) ?? -1;
    return {
      newestOf,
      newestFirst: (keys: Iterable<string>) => [...keys].sort((a, b) => newestOf(b) - newestOf(a)),
      checkpoint: (key: string, windowFrom: number) =>
        newestOf(key) < 0 ? windowFrom : newestOf(key) + 1,
    };
  };

  async function collect(
    selection: typeof queries.partition,
    params: Params,
    part: string,
    credited: ReadonlyMap<string, Census>,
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
    const reviews: GithubReceipt[] = [];
    const runs: WorkflowRun[] = [];
    const checks: CheckObservation[] = [];
    const jobs: WorkflowJob[] = [];
    await together(signal, [
      async (reading) => {
        const rows = read(`github ${part}`, selection.github, params, decode.github, reading);
        for await (const row of rows) {
          if (!isCredited(row.repo, row.number)) continue;
          receipt(row.repo, row.number, row.receivedAt);
          if (row.kind === "review") reviews.push(row);
          else {
            into.snapshots.push({ ...snapshot(row), repo: intern(row.repo) });
            const queued = queueReceipt(row);
            if (queued)
              into.queue.push({
                ...queued,
                repo: intern(queued.repo),
                reason: intern(queued.reason),
              });
          }
        }
      },
      async (reading) => {
        for await (const row of read(
          `runs ${part}`,
          selection.runs,
          params,
          decode.runs,
          reading
        )) {
          const pulls = row.pulls.filter((number) => isCredited(row.repo, number));
          runs.push({ ...row, pulls });
          const attempt = intern(attemptKey(row.repo, row.id, row.attempt));
          for (const number of pulls) {
            const key = pullKey(row.repo, number);
            const attempts = into.attempts.get(key) ?? new Set<string>();
            attempts.add(attempt);
            into.attempts.set(key, attempts);
          }
        }
      },
      async (reading) => {
        const rows = read(`checks ${part}`, selection.checks, params, decode.checks, reading);
        for await (const row of rows) if (isCredited(row.repo, row.number)) checks.push(row);
      },
      async (reading) => {
        for await (const row of read(`jobs ${part}`, selection.jobs, params, decode.jobs, reading))
          jobs.push(row);
      },
    ]);
    for (const unit of [...reviewUnits(reviews), ...workflowUnits(runs, jobs, checks, receipt)]) {
      unit.repo = intern(unit.repo);
      unit.label = intern(unit.label);
      if (unit.outcome !== null) unit.outcome = intern(unit.outcome);
      if (unit.revision !== null) unit.revision = intern(unit.revision);
      if (unit.runId !== null) unit.runId = intern(unit.runId);
      into.units.push(unit);
    }
  }

  function loader(
    credited: ReadonlyMap<string, Census>,
    cut: ReadCut,
    observedAt: number,
    signal: AbortSignal
  ) {
    const collected: Collected = {
      snapshots: [],
      queue: [],
      units: [],
      earliest: new Map(),
      attempts: new Map(),
    };
    const intern = interner();
    const loaded = new Set<string>();
    const stats = { slowdown: 1, unitsEach: unitsPerPull };
    return {
      collected,
      loaded,
      stats,
      async read(keys: readonly string[]) {
        for (let start = 0; start < keys.length; start += pullsPerRead) {
          const batch = keys.slice(start, start + pullsPerRead);
          const pulls = batch.map((key) => credited.get(key)).filter((pull) => pull !== undefined);
          const params = {
            repos: pulls.map(({ repo }) => repo),
            numbers: pulls.map(({ number }) => number),
            from: cut.from,
            observedAt,
          };
          const name = `(${pulls.length} listed pull requests)`;
          const began = now();
          const before = collected.units.length;
          await collect(
            queries.listed,
            params,
            name,
            credited,
            cut.from,
            collected,
            intern,
            signal
          );
          for (const key of batch) loaded.add(key);
          stats.slowdown = Math.max(
            stats.slowdown,
            (now() - began) / (readMs + readMsPerPull * batch.length)
          );
          stats.unitsEach = Math.max(
            stats.unitsEach,
            (collected.units.length - before) / batch.length
          );
        }
      },
    };
  }

  return {
    surface: pullsSurface,
    async prepare(
      cut: ReadCut,
      signal: AbortSignal,
      context: SurfaceStepContext
    ): Promise<WriteGeneration | PartialWrite> {
      const observedAt = cut.observedAt ?? cut.to;
      const since = context.last?.observedAt ?? null;
      const kept = since !== null ? keptState(context.db, since) : null;
      const credits: Credit[] = [];
      let newest = new Map<string, number | null>();
      const changedPulls = new Set<string>();
      const changedAttempts = new Set<string>();
      // With the model's newest receipts at the previous cutoff, the newest receipts wait for the
      // changed pull requests and read only those again; without them, all three reads run at once.
      const keepsNewest = kept !== null && since !== null && newestCut(context.db) === since;
      const reads = [
        async (reading: AbortSignal) => {
          for await (const row of read("credits", queries.credits, {}, decode.credits, reading))
            credits.push(row);
          context.preparePullCredits?.(mergedPullCredits(credits));
        },
      ];
      if (!keepsNewest)
        reads.push(async (reading) => {
          newest = await readNewest(
            observedAt,
            reading,
            context.db,
            undefined,
            context.resetCheckpoint
          );
        });
      if (kept && since !== null)
        reads.push(async (reading) => {
          const params = { since: since - overlapMs, from: cut.from, observedAt };
          for await (const row of read("changed", queries.changed, params, decode.changed, reading))
            if (row.kind === "pull") changedPulls.add(pullKey(row.repo, row.number));
            else changedAttempts.add(attemptKey(row.repo, row.id, row.attempt));
        });
      await together(signal, reads);
      const credited = census(credits, observedAt);
      if (keepsNewest && kept && since !== null) {
        const changed = new Set(changedPulls);
        for (const [key, attempts] of kept.attempts)
          if (attempts.some((attempt) => changedAttempts.has(attempt))) changed.add(key);
        newest = await readNewest(observedAt, signal, context.db, { since, changed, credited });
      }
      const captured = Date.now();
      const { budgetEndsAt } = context;
      const stale = new Set<string>(changedPulls);
      if (kept) {
        for (const [key, attempts] of kept.attempts)
          if (attempts.some((attempt) => changedAttempts.has(attempt))) stale.add(key);
        for (const [key, record] of credited)
          if (kept.census.get(key)?.terminal !== record.terminal) stale.add(key);
        for (const [key, { earliest }] of kept.loaded)
          if (earliest !== null && earliest < cut.from) stale.add(key);
      }
      const wasBehind = kept ? behindPulls(context.db) : new Map<string, number>();
      for (const key of wasBehind.keys()) stale.add(key);
      for (const key of stale) if (!credited.has(key) || !kept?.loaded.has(key)) stale.delete(key);
      const behind = new Map<string, number>();
      const removed = kept
        ? [...new Set([...kept.loaded.keys(), ...kept.census.keys()])].filter(
            (key) => !credited.has(key)
          )
        : [];
      const recensused = kept
        ? [...credited]
            .filter(
              ([key, record]) =>
                !kept.loaded.has(key) && kept.census.get(key)?.terminal !== record.terminal
            )
            .map(([key]) => key)
        : [];
      const first = !kept;
      const reading = loader(credited, cut, observedAt, signal);
      const { collected, loaded: load, stats } = reading;
      const room = () => {
        const written = load.size + removed.length + recensused.length;
        const fixed =
          now() +
          stats.slowdown * readMs +
          writeBaseMs +
          collected.units.length * writeMsPerUnit +
          written * writeMsPerPull;
        const each =
          stats.slowdown * readMsPerPull + stats.unitsEach * writeMsPerUnit + writeMsPerPull;
        return Math.floor((budgetEndsAt - marginMs - fixed) / each);
      };
      const readWithinBudget = async (keys: readonly string[], smallest: number) => {
        let rest = keys;
        while (rest.length > 0) {
          const fit = Math.min(pullsPerRead, room());
          if (fit < 1 || fit < Math.min(rest.length, smallest, pullsPerRead)) break;
          await reading.read(rest.slice(0, fit));
          rest = rest.slice(fit);
        }
        return rest;
      };
      const { newestFirst, checkpoint } = byNewest(newest);
      for (const key of await readWithinBudget(newestFirst(stale), 1))
        behind.set(
          key,
          Math.min(wasBehind.get(key) ?? Number.POSITIVE_INFINITY, since ?? observedAt)
        );
      if (behind.size === 0 && kept && context.last?.completeFrom === null)
        await readWithinBudget(
          repairDay(kept.loaded, newest, (key) => !load.has(key) && credited.has(key)),
          smallestRead
        );
      const [next] = newestFirst(
        [...credited.keys()].filter((key) => !load.has(key) && !kept?.loaded.has(key))
      );
      const pending = next !== undefined || behind.size > 0;
      const completeFrom = pending
        ? Math.max(cut.from + 1, next === undefined ? cut.from : checkpoint(next, cut.from))
        : null;
      const previous = context.last?.completeFrom ?? null;
      const touched = [...new Set([...load, ...removed, ...recensused])];
      const write: WriteGeneration = (db, generation) => {
        db.run("DELETE FROM pulls_credit");
        const credit = db.query(`INSERT OR IGNORE INTO pulls_credit
          (issue_key, repo, number, project, terminal, terminal_at) VALUES (?, ?, ?, ?, ?, ?)`);
        for (const row of credits)
          credit.run(row.issueKey, row.repo, row.number, row.project, row.terminal, row.terminalAt);
        writeNewest(db, observedAt, newest);
        if (first)
          for (const table of ["pulls_snapshot", "pulls_queue", "pulls_event", "pulls_load"])
            db.run(`DELETE FROM ${table}`);
        if (first) db.run("DELETE FROM pulls_behind");
        writeLoaded(db, collected, [...load], [], first ? [] : touched, credited, cut.from);
        writeBehind(db, [...load, ...removed], behind);
        preparePulls(
          db,
          { generation, captured, observedAt },
          first ? "all" : touched.map(keyParts)
        );
        return undefined;
      };
      if (completeFrom === null) return write;
      return previous !== null && previous <= cut.from
        ? { write, completeFrom, invalidates: true }
        : { write, completeFrom };
    },

    prepareHistory: withReplicaScope(async function prepareHistory(
      cut: ReadCut,
      signal: AbortSignal,
      context: SurfaceStepContext
    ): Promise<WriteGeneration | HistoryPart | null> {
      const previous = context.last?.completeFrom ?? null;
      if (previous === null) {
        newestRead = undefined;
        return null;
      }
      const observedAt = cut.observedAt ?? cut.to;
      const size = Math.min(partPulls, pullsPerRead);
      const predicted = historySlowdown * (readMs + readMsPerPull * size) + historyWriteMs;
      if (now() + predicted > context.budgetEndsAt) return null;
      await store.proveReplica?.(signal);
      const credited = creditCensus(context.db, observedAt);
      const loaded = loadedPulls(context.db);
      const newest = await readNewest(observedAt, signal, context.db);
      const { newestOf, newestFirst, checkpoint } = byNewest(newest);
      const behindKeys = newestFirst(
        [...behindPulls(context.db).keys()].filter((key) => credited.has(key) && loaded.has(key))
      );
      const waiting = newestFirst([...credited.keys()].filter((key) => !loaded.has(key)));
      const dated = waiting.filter((key) => newestOf(key) >= 0);
      const firstBehind = behindKeys.slice(0, size);
      let take = Math.min(Math.max(size - firstBehind.length, 1), dated.length);
      while (take < dated.length && newestOf(dated[take] ?? "") === newestOf(dated[take - 1] ?? ""))
        take++;
      const fresh = dated.slice(0, take);
      const [next] = dated.slice(take);
      const marked = next === undefined ? waiting.filter((key) => newestOf(key) < 0) : [];
      const part = [...firstBehind, ...fresh];
      const reading = loader(credited, cut, observedAt, signal);
      await reading.read(part);
      await store.proveReplica?.(signal);
      const unavailable = unavailableReplicaStatus();
      historySlowdown = reading.stats.slowdown;
      const end = prefixWithin(
        part,
        rowsByPull(reading.collected),
        newestOf,
        historyUnits ?? historyWriteMs / historyMsPerUnit
      );
      const updated = part.slice(0, Math.min(end, firstBehind.length));
      const firstGroup = fresh.filter((key) => newestOf(key) === newestOf(fresh[0] ?? ""));
      const added = end > firstBehind.length ? part.slice(firstBehind.length, end) : firstGroup;
      const kept = [...updated, ...added];
      onlyPulls(reading.collected, new Set(kept));
      const following = added.length < fresh.length ? fresh[added.length] : next;
      const written = following === next ? marked : [];
      const behindLeft = behindKeys.length > updated.length;
      const completeFrom =
        following !== undefined
          ? Math.min(checkpoint(following, cut.from), previous - 1)
          : behindLeft
            ? previous - 1
            : null;
      const units = reading.collected.units.length;
      const write: WriteGeneration = (db, generation) => {
        const started = performance.now();
        const stamp = db
          .query<{ captured: number }, [string]>(
            "SELECT captured FROM pulls_cut WHERE generation = ?"
          )
          .get(generation);
        const touched = [...kept, ...written];
        writeLoaded(db, reading.collected, kept, written, touched, credited, cut.from);
        writeBehind(db, updated, new Map());
        preparePulls(
          db,
          { generation, captured: stamp?.captured ?? observedAt, observedAt },
          touched.map(keyParts)
        );
        const elapsed = Math.max(performance.now() - started, 1);
        if (units >= historyLearnUnits)
          historyMsPerUnit = Math.max(writeMsPerUnit, (historyMsPerUnit + elapsed / units) / 2);
        if (historyPulls === undefined && kept.length > 0) {
          const scaled =
            kept.length < part.length
              ? Math.round(kept.length * 1.25)
              : Math.round((kept.length * historyWriteMs) / elapsed);
          partPulls = Math.max(
            historyLeastPulls,
            Math.min(pullsPerRead, Math.round(partPulls * 1.5), scaled)
          );
        }
        return undefined;
      };
      if (completeFrom === null) newestRead = undefined;
      if (unavailable.length > 0)
        return { write, completeFrom, unavailableReplicaSources: unavailable };
      return completeFrom === null ? write : { write, completeFrom };
    }, "pullsHistory"),
  };
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [pullsStep(store)];
}
