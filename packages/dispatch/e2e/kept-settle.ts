/** The wait for a settled ask kept count (cybermonklabs/legion#10660) before a corpus run's first
 *  timed or compared request (`DISPATCH_E2E_CORPUS=1`). A corpus run's stack boots over a seeded or
 *  copied database, where each server's first start counts every ask beside whatever the run times;
 *  an ordinary run boots over a fresh, migrated database and does not wait. Settled: every ask
 *  has its `backlink_counts` row, keyed as the worker keys it (`refs/kept_counts_worker.go`:
 *  target_kind 'ask' and the ask's id as text), and `backlink_marks` and `backlink_pending` are
 *  empty; a database whose schema holds no `backlink_counts` owes the worker nothing. */
import { sqlScriptAt } from "./psql";

/** One reading as one line, `... settled=t` or `... settled=f`. It is the same psql script the
 *  harness Jobs' `kept-settle.sh` reads, so a record from either names the same counts; psql's
 *  `\gset` and `\if` keep a schema without #10660's tables from parsing the read. */
export const keptSettleScript = `select (pg_catalog.to_regclass('public.backlink_counts') is not null) as kept_present \\gset
\\if :kept_present
select 'kept=present asks=' || s.asks || ' rows=' || s.rows_ || ' missing=' || s.missing || ' marks=' || s.marks
  || ' pending=' || s.pending || ' definitions=' || s.definitions || ' storages=' || s.storages || ' epoch=' || s.epoch
  || ' newest_count_age_s=' || coalesce(s.newest_age::text, 'none')
  || ' settled=' || case when s.missing = 0 and s.marks = 0 and s.pending = 0 then 't' else 'f' end
from (
  select
    (select count(*) from public.asks) as asks,
    (select count(*) from public.backlink_counts where target_kind = 'ask') as rows_,
    (select count(*) from public.asks a
      where not exists (select from public.backlink_counts c where c.target_kind = 'ask' and c.target_id = a.id::text)) as missing,
    (select count(*) from public.backlink_marks) as marks,
    (select count(*) from public.backlink_pending) as pending,
    (select count(distinct definition) from public.backlink_counts) as definitions,
    (select count(distinct storage) from public.backlink_counts) as storages,
    (select epoch from public.backlink_count_epochs) as epoch,
    (select round(extract(epoch from now() - max(counted_at)))::bigint from public.backlink_counts) as newest_age
) s;
\\else
select 'kept=absent settled=t';
\\endif
`;

/** What this module's lines are prefixed with. */
const named = "e2e/kept-settle.ts";

/** The bound of the wait when `DISPATCH_E2E_KEPT_SETTLE_SECONDS` names none: a seeded corpus's
 *  first start counts every ask, about 2.3 minutes for the 29,124 asks of c-shaped's copy, and a
 *  clone of a settled template reads settled at once. */
const defaultBoundSeconds = 1800;

/** How often the wait reads, and how often it says how far the count has come. */
const pollMs = 2000;
const progressMs = 60_000;

export interface KeptSettleDeps {
  read: (url: string) => Promise<string>;
  now: () => number;
  sleep: (ms: number) => Promise<void>;
  log: (line: string) => void;
}

const realDeps: KeptSettleDeps = {
  read: (url) => sqlScriptAt(url, keptSettleScript),
  now: () => Date.now(),
  sleep: (ms) => Bun.sleep(ms),
  log: (line) => console.error(line),
};

/** The wait's bound in seconds, from `DISPATCH_E2E_KEPT_SETTLE_SECONDS`; anything but a positive
 *  whole number is refused. */
export function keptSettleBoundSeconds(env: NodeJS.ProcessEnv): number {
  const given = env.DISPATCH_E2E_KEPT_SETTLE_SECONDS;
  if (given === undefined || given === "") return defaultBoundSeconds;
  if (!/^[1-9][0-9]*$/.test(given)) {
    throw new Error(
      `DISPATCH_E2E_KEPT_SETTLE_SECONDS must be a positive whole number of seconds, not ${JSON.stringify(given)}`
    );
  }
  return Number(given);
}

/** Reads the database `url` names every 2 s until it reads settled, and logs one `KEPT-SETTLED`
 *  line with that reading, the server it waited for and the seconds it waited; every 60 s it logs
 *  a `KEPT-SETTLE` line with the reading so far. Past the bound it throws `KEPT-SETTLE-TIMEOUT`
 *  with the last reading, and a reading psql cannot make throws `KEPT-SETTLE-FAILED`: either fails
 *  the run before its first request. */
export async function waitForSettledKeptCount(
  url: string,
  server: string,
  boundSeconds: number,
  deps: KeptSettleDeps = realDeps
): Promise<string> {
  const started = deps.now();
  let shown = started;
  for (;;) {
    let line: string;
    try {
      line = await deps.read(url);
    } catch (error) {
      throw new Error(
        `${named}: KEPT-SETTLE-FAILED server=${server} the reading failed: ${String(error)}`
      );
    }
    const waited = Math.floor((deps.now() - started) / 1000);
    const reading = `server=${server} waited_s=${waited} bound_s=${boundSeconds} ${line}`;
    if (line.endsWith(" settled=t")) {
      deps.log(`${named}: KEPT-SETTLED ${reading}`);
      return line;
    }
    if (deps.now() - started >= boundSeconds * 1000) {
      throw new Error(`${named}: KEPT-SETTLE-TIMEOUT ${reading}`);
    }
    if (deps.now() - shown >= progressMs) {
      deps.log(`${named}: KEPT-SETTLE ${reading}`);
      shown = deps.now();
    }
    await deps.sleep(pollMs);
  }
}

/** In a corpus run (`DISPATCH_E2E_CORPUS=1`), waits for each stack's database, which every server
 *  of that stack reads, its two processes in a run of `DISPATCH_E2E_PROCESSES=2`; any other run
 *  waits for nothing and logs nothing. */
export async function settleCorpusStacks(
  stacks: readonly { index: number; env: Readonly<Record<string, string>> }[],
  env: NodeJS.ProcessEnv,
  wait: typeof waitForSettledKeptCount = waitForSettledKeptCount
): Promise<void> {
  if (env.DISPATCH_E2E_CORPUS !== "1") return;
  const bound = keptSettleBoundSeconds(env);
  for (const stack of stacks) {
    const url = stack.env.DATABASE_URL;
    if (url === undefined || url === "") {
      throw new Error(
        `${named}: stack ${stack.index} of a corpus run names no DATABASE_URL to wait on`
      );
    }
    await wait(url, `stack-${stack.index}`, bound);
  }
}
