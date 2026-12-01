/** `bun e2e/tools/issue-read-cost.ts`, from `packages/dispatch`: reads what the issue read's memo
 *  costs (`c-memo-cost` of the load-time part, decision 628). It starts one stack of the e2e
 *  harness in two-process mode (`e2e/harness-processes.ts`): Dispatch A runs the build
 *  `DISPATCH_E2E_SERVER_BIN` names, the head, and Dispatch B the build `DISPATCH_E2E_BINARY_B` names,
 *  the head with the memo's commits reverted, both against the stack's one database. It seeds the
 *  seed every load row reads, the issue of the largest issue's shape whose spec opens with its
 *  summary callout (`seedLargestShapeWithSummary` of `e2e/issue-page-load.ts`), waits for the seed
 *  to settle, and then reads `GET /api/v1/issues/<the seed's key>` as the load rows' reader, each
 *  read pinned to one process (`pinnedTo`) through the stack's one origin, its round-robin proxy,
 *  which every read of either build passes alike (the server answers a request whose Host is not
 *  the dashboard's origin 421), in four turns: A, B, B, A, so each
 *  of the two rounds reads each build once and the two rounds read them in the other order. Each
 *  turn makes 20 reads to warm up and then 200, one at a time, each timed from the request's start
 *  to the last byte of its answer as this client reads it, and prints their 50th and 90th
 *  percentiles (the nearest rank). Each round then prints the head's 90th percentile less B's,
 *  which the check bounds at 10 ms.
 *
 *  Run it where the client and the servers share one machine, as the check asks (a builds Job), with
 *  `DISPATCH_E2E_PROCESSES=2` and the variables the harness reads to start a stack beside the two
 *  builds (`DISPATCH_E2E_PG_BIN`, `DISPATCH_E2E_BROKER_BIN_DIR`, …: `e2e/global-setup.ts`). B serves
 *  the web app of the directory beside its binary (`webDistOf`), which the reads here never load.
 *
 *  Every line a reader acts on starts with `ISSUE-READ-COST`. It stops, naming why, where A's answer
 *  holds no memo or B's holds one: the seed would then not be the seed with its callout, or the two
 *  builds would not be the head and the head without the memo, and the readings would bound
 *  nothing. */
import { startStacks, stopStacks } from "../harness-pool";

/** How many reads warm a turn up, and how many it times. */
const WARM_UP_READS = 20;
const TIMED_READS = 200;

/** The turns, each the process it reads: two rounds, the second in the other order. */
const TURNS = ["a", "b", "b", "a"] as const;
type Process = (typeof TURNS)[number];

/** What each process serves, for the lines this prints. */
const BUILDS: Readonly<Record<Process, string>> = {
  a: "head",
  b: "head without the memo",
};

/** How long the workspace's event head must hold still before the reads, and the longest the
 *  settling may take: an edit notice comes at most 30 s after the version it names, and one sweep
 *  of 5 s later (`e2e/issue-page-t-rows.ts`' `owedEditNotices`), so 45 s with no event means no
 *  notice is still to come. */
const SETTLED_MS = 45_000;
const SETTLE_TIMEOUT_MS = 300_000;

/** The reader every load row reads as. */
const READER = "alice";

/** The `p`th percentile of `readings` by the nearest rank: the smallest reading with at least `p`
 *  per cent of the readings at or below it. */
function percentile(readings: readonly number[], p: number): number {
  const sorted = [...readings].sort((left, right) => left - right);
  return sorted[Math.max(0, Math.ceil((p / 100) * sorted.length) - 1)] ?? Number.NaN;
}

function ms(value: number): string {
  return value.toFixed(2);
}

const [stack] = await startStacks(1);
try {
  if (stack === undefined) throw new Error("the harness started no stack");
  // `e2e/api.ts` and the seed read the stack they address from the environment as they load, so
  // they load once the stack's variables are in it.
  Object.assign(process.env, stack.env);
  const { harnessProcessCount, pinnedTo } = await import("../harness-processes");
  if (harnessProcessCount !== 2) {
    throw new Error("set DISPATCH_E2E_PROCESSES=2: the reads compare two builds of one database");
  }
  const { baseUrl, userHeaders } = await import("../api");
  const { resetDatabase } = await import("../seed");
  const { seedLargestShapeWithSummary } = await import("../issue-page-load");
  const pinned: Readonly<Record<Process, Record<string, string>>> = {
    a: pinnedTo("a"),
    b: pinnedTo("b"),
  };

  await resetDatabase();
  const seeded = await seedLargestShapeWithSummary();
  const headers = await userHeaders(READER);
  console.log(`ISSUE-READ-COST seed ${seeded.key} written; waiting for its events to settle`);

  // The seed is settled once the workspace's event head (`/auth/whoami`'s `event_head`, which
  // `seedEventsLanded` of `e2e/issue-page-t-tree.ts` reads) holds still for SETTLED_MS.
  const started = Date.now();
  let head: unknown;
  let still = Date.now();
  for (;;) {
    const answer = (await (await fetch(new URL("/auth/whoami", baseUrl), { headers })).json()) as {
      event_head?: unknown;
    };
    if (answer.event_head !== head) {
      head = answer.event_head;
      still = Date.now();
    }
    if (Date.now() - still >= SETTLED_MS) break;
    if (Date.now() - started > SETTLE_TIMEOUT_MS) {
      throw new Error(
        `the event head was still moving ${SETTLE_TIMEOUT_MS / 1000} s after the seed`
      );
    }
    await Bun.sleep(1_000);
  }
  console.log(
    `ISSUE-READ-COST settled after ${Math.round((Date.now() - started) / 1000)} s at event head ${String(head)}`
  );

  const path = `/api/v1/issues/${seeded.key}`;
  /** One read of the issue at `served`, its duration in ms, and whether its answer holds `memo`. */
  const read = async (served: Process): Promise<{ duration: number; memo: boolean }> => {
    const begun = performance.now();
    const response = await fetch(new URL(path, baseUrl), {
      headers: { ...headers, ...pinned[served] },
    });
    const body = await response.text();
    const duration = performance.now() - begun;
    if (!response.ok) {
      throw new Error(`GET ${path} at ${served} answered ${response.status}: ${body}`);
    }
    return { duration, memo: "memo" in (JSON.parse(body) as object) };
  };

  const p90s: [Partial<Record<Process, number>>, Partial<Record<Process, number>>] = [{}, {}];
  for (const [turn, served] of TURNS.entries()) {
    const round = turn < 2 ? 0 : 1;
    for (let at = 0; at < WARM_UP_READS; at += 1) await read(served);
    const readings: number[] = [];
    let memo = false;
    for (let at = 0; at < TIMED_READS; at += 1) {
      const reading = await read(served);
      readings.push(reading.duration);
      memo ||= reading.memo;
    }
    if (memo !== (served === "a")) {
      throw new Error(
        `the read of ${seeded.key} at ${served} (${BUILDS[served]}) answers ${memo ? "a" : "no"} memo: ` +
          "A must be the head on the seed with its summary callout, and B the head without the memo"
      );
    }
    const p50 = percentile(readings, 50);
    const p90 = percentile(readings, 90);
    p90s[round][served] = p90;
    console.log(
      `ISSUE-READ-COST turn=${turn + 1} round=${round + 1} process=${served} build="${BUILDS[served]}" ` +
        `memo=${memo} reads=${readings.length} p50=${ms(p50)} p90=${ms(p90)} ` +
        `min=${ms(Math.min(...readings))} max=${ms(Math.max(...readings))}`
    );
  }
  for (const [round, reading] of p90s.entries()) {
    const withMemo = reading.a ?? Number.NaN;
    const without = reading.b ?? Number.NaN;
    console.log(
      `ISSUE-READ-COST round=${round + 1} p90 head=${ms(withMemo)} without=${ms(without)} ` +
        `over=${ms(withMemo - without)} bound=10 ${withMemo - without <= 10 ? "holds" : "fails"}`
    );
  }
} finally {
  await stopStacks(false);
}
