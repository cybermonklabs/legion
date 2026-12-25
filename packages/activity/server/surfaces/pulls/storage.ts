import type { Database } from "bun:sqlite";
import type { PartialWrite, RefreshStep, SurfaceStepContext, WriteGeneration } from "../../model";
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

function keptState(db: Database, observedAt: number) {
  const credits = db
    .query<
      { repo: string; number: number; terminal: Credit["terminal"]; terminalAt: number | null },
      []
    >("SELECT repo, number, terminal, terminal_at AS terminalAt FROM pulls_credit")
    .all()
    .map((row) => ({ ...row, issueKey: "", project: "" }));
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
  return { census: census(credits, observedAt), loaded, attempts };
}

/** The most pull requests one store read lists, and the clock the step reads its budget by. */
export interface PullsStepOptions {
  pullsPerRead?: number;
  now?: () => number;
}

/**
 * The Pulls refresh step. Each refresh reads, whole, the pull requests changed since the step's
 * last kept preparation. Until every credited pull request is loaded, it then reads the others,
 * newest receipt first, as many as its prediction of the reads and the write leaves room for in
 * the budget, and returns a write complete from the start of the UTC day after the newest receipt
 * of a pull request it has not loaded. Once all are loaded, it re-reads, within the budget, the
 * pull requests loaded longest ago whose newest receipt is on the latest day among them.
 */
export function pullsStep(
  store: StoreReader,
  { pullsPerRead = 2_000, now = Date.now }: PullsStepOptions = {}
): RefreshStep {
  const read = <T>(
    name: string,
    sql: string,
    params: Params,
    decoder: (raw: unknown) => T,
    signal: AbortSignal
  ) => named(name, store(sql, params, decoder, signal, executionSeconds), signal);

  async function collect(
    selection: typeof queries.partition,
    params: Params,
    part: string,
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
      const newest = new Map<string, number | null>();
      const changedPulls = new Set<string>();
      const changedAttempts = new Set<string>();
      const reads = [
        async (reading: AbortSignal) => {
          for await (const row of read("credits", queries.credits, {}, decode.credits, reading))
            credits.push(row);
        },
        async (reading: AbortSignal) => {
          const params = { observedAt };
          for await (const row of read("newest", queries.newest, params, decode.newest, reading))
            newest.set(pullKey(row.repo, row.number), row.newest);
        },
      ];
      if (kept && since !== null)
        reads.push(async (reading) => {
          const params = { since: since - overlapMs, from: cut.from, observedAt };
          for await (const row of read("changed", queries.changed, params, decode.changed, reading))
            if (row.kind === "pull") changedPulls.add(pullKey(row.repo, row.number));
            else changedAttempts.add(attemptKey(row.repo, row.id, row.attempt));
        });
      await together(signal, reads);
      const captured = Date.now();
      const credited = census(credits, observedAt);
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
      for (const key of stale) if (!credited.has(key) || !kept?.loaded.has(key)) stale.delete(key);
      const load = new Set<string>();
      const dropped = new Set<string>();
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
      const intern = interner();
      const collected: Collected = {
        snapshots: [],
        queue: [],
        units: [],
        earliest: new Map(),
        attempts: new Map(),
      };
      const first = !kept;
      let slowdown = 1;
      let unitsEach = unitsPerPull;
      const readPulls = async (keys: readonly string[]) => {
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
          for (const key of batch) load.add(key);
          slowdown = Math.max(slowdown, (now() - began) / (readMs + readMsPerPull * batch.length));
          unitsEach = Math.max(unitsEach, (collected.units.length - before) / batch.length);
        }
      };
      const room = () => {
        const written = load.size + removed.length + recensused.length;
        const fixed =
          now() +
          slowdown * readMs +
          writeBaseMs +
          collected.units.length * writeMsPerUnit +
          written * writeMsPerPull;
        const each = slowdown * readMsPerPull + unitsEach * writeMsPerUnit + writeMsPerPull;
        return Math.floor((budgetEndsAt - marginMs - fixed) / each);
      };
      const readWithinBudget = async (keys: readonly string[], smallest: number) => {
        let rest = keys;
        while (rest.length > 0) {
          const fit = Math.min(pullsPerRead, room());
          if (fit < 1 || fit < Math.min(rest.length, smallest, pullsPerRead)) break;
          await readPulls(rest.slice(0, fit));
          rest = rest.slice(fit);
        }
        return rest;
      };
      const newestOf = (key: string) => newest.get(key) ?? -1;
      const newestFirst = (keys: Iterable<string>) =>
        [...keys].sort((a, b) => newestOf(b) - newestOf(a));
      for (const key of await readWithinBudget(newestFirst(stale), 1)) dropped.add(key);
      const unloaded = () =>
        newestFirst(
          [...credited.keys()].filter(
            (key) => !load.has(key) && (dropped.has(key) || !kept?.loaded.has(key))
          )
        );
      const waiting = unloaded();
      if (dropped.size === 0 && waiting.length > 0) await readWithinBudget(waiting, smallestRead);
      else if (dropped.size === 0 && kept)
        await readWithinBudget(
          repairDay(kept.loaded, newest, (key) => !load.has(key) && credited.has(key)),
          smallestRead
        );
      const [next] = unloaded();
      const windowDay = dayStart(cut.from);
      const completeFrom =
        next === undefined
          ? null
          : Math.max(windowDay, newestOf(next) < 0 ? windowDay : dayStart(newestOf(next)) + dayMs);
      const touched = [...new Set([...load, ...removed, ...dropped, ...recensused])].map((key) => {
        const split = key.lastIndexOf("#");
        return { repo: key.slice(0, split), number: Number(key.slice(split + 1)) };
      });
      const write: WriteGeneration = (db, generation) => {
        collected.snapshots.sort(byReceipt);
        collected.queue.sort(byReceipt);
        collected.units = inEventKeyOrder(collected.units);
        db.run("DELETE FROM pulls_credit");
        const credit = db.query(`INSERT OR IGNORE INTO pulls_credit
          (issue_key, repo, number, project, terminal, terminal_at) VALUES (?, ?, ?, ?, ?, ?)`);
        for (const row of credits)
          credit.run(row.issueKey, row.repo, row.number, row.project, row.terminal, row.terminalAt);
        if (first) {
          for (const table of ["pulls_snapshot", "pulls_queue", "pulls_event", "pulls_load"])
            db.run(`DELETE FROM ${table}`);
        } else {
          const deletes = ["pulls_snapshot", "pulls_queue", "pulls_event", "pulls_load"].map(
            (table) => db.query(`DELETE FROM ${table} WHERE repo = ? AND number = ?`)
          );
          for (const { repo, number } of touched)
            for (const remove of deletes) remove.run(repo, number);
        }
        const snapshot = db.query(`INSERT OR IGNORE INTO pulls_snapshot
          (repo, number, received, id, updated, merged_at, state, head_sha, title, search)
          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`);
        for (const row of collected.snapshots)
          snapshot.run(
            row.repo,
            row.number,
            row.received,
            row.id,
            row.updated,
            row.merged,
            row.state,
            row.head,
            row.title,
            row.search
          );
        const queue = db.query(`INSERT OR IGNORE INTO pulls_queue
          (repo, number, received, id, action, reason, native) VALUES (?, ?, ?, ?, ?, ?, ?)`);
        for (const row of collected.queue)
          queue.run(row.repo, row.number, row.received, row.id, row.action, row.reason, row.native);
        const event = db.query(`INSERT OR REPLACE INTO pulls_event
          (repo, number, undated, timeline, id, visible, received, until, unknown_from, kind,
            label, outcome, revision, run_id, attempt)
          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`);
        for (const row of collected.units)
          event.run(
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
            row.attempt
          );
        const loaded =
          db.query(`INSERT OR REPLACE INTO pulls_load (repo, number, window_from, earliest)
          VALUES (?, ?, ?, ?)`);
        for (const key of load) {
          const pull = credited.get(key);
          if (pull)
            loaded.run(pull.repo, pull.number, cut.from, collected.earliest.get(key) ?? null);
        }
        preparePulls(db, { generation, captured, observedAt }, first ? "all" : touched);
        return undefined;
      };
      return completeFrom === null ? write : { write, completeFrom };
    },
  };
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [pullsStep(store)];
}
