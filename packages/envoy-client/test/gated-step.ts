import { existsSync, mkdirSync, readFileSync, watch, writeFileSync } from "node:fs";
import { join } from "node:path";
import { settled, until } from "@legion/test-fixtures/wait";
import { type Checkout, DISPATCH_CLI, outcomes, type Reported } from "./ci-report-step";
import type { CIResultsStack, JobRun, StoredResult } from "./ci-results-stack";

// The gated step of ci-report.live.test.ts: the job's last step with test/gated-cli.ts in front
// of each call of the real CLI, so that a row can change the world between the step's first write
// and its second. The expired-grant test ends the run's grant there. Its control leaves
// the grant live. Test-only: nothing outside this package's tests imports it.

/** The gate in front of each call of the step's CLI (gated-cli.ts, beside this file): the first
 *  call runs at once, and each later one waits for the row's `release`. */
const GATED_CLI = join(import.meta.dir, "gated-cli.ts");
/** The line every refusal of either port of a broker is logged as (answer.RefusalMessage). */
const REFUSAL_LINE = "broker: answer refused";
/** What the CLI says when the airlock's proxy refuses its CONNECT with 407: the `said` of the line
 *  it prints for a grant that ended, {"airlock_refused":{"status":407,"code":"GRANT_NOT_LIVE",
 *  "said":…}}, which ci-report prints in that check's why. */
const TUNNEL_REFUSED_407 =
  "AIRLOCK_TUNNEL_REFUSED: the airlock proxy refused the connection (407 Proxy Authentication Required); nothing was sent to Dispatch";

/** The writes, refusals and stored rows that the two grant tests compare. */
export interface Gated {
  /** The commit the step reported at. */
  readonly sha: string;
  /** The first call's exit status, read before any later call ran, and the rows stored then. */
  readonly firstExit: string;
  readonly storedFirst: string[];
  /** How many result grants the row ended between the first call and the second. */
  readonly grantsEnded: number;
  readonly code: number;
  readonly lines: string[];
  /** For each line, whether its why starts with the code of a grant that is not live. */
  readonly grantEnd: boolean[];
  /** For each line, whether its why holds the CLI's own words for the airlock's 407 at the
   *  CONNECT (dispatch-job-result.test.ts). */
  readonly airlockWords: boolean[];
  readonly counted: string | undefined;
  /** Each call's exit status as its gate wrote it, in call order, "none" for a call that
   *  wrote none. */
  readonly exits: string[];
  /** Each refusal the brokers logged after the first call. */
  readonly refusals: Record<string, unknown>[];
  /** The result writes Dispatch served after the first call. */
  readonly posts: number;
  readonly stored: string[];
}

/** What `gatedStep` reads of the suite that runs it, each under the suite's own name. */
export interface GatedSuite {
  /** The suite's scratch directory: each step's gate directory is under its gates/. */
  readonly work: string;
  /** The spec files of the four checks, and those checks in the order the step calls them. */
  readonly SPEC_FOUR: string;
  readonly FOUR: readonly string[];
  readonly running: () => CIResultsStack;
  readonly checkoutOf: (name: string, spec: string) => Checkout;
  readonly jobOf: (checkout: Checkout, checkRunId: number) => JobRun;
  readonly lastStep: (
    checkout: Checkout,
    run: JobRun,
    fixture: string,
    options: { readonly dispatchCli: string; readonly env: Readonly<Record<string, string>> }
  ) => Promise<Reported>;
  readonly described: (rows: readonly StoredResult[]) => string[];
  readonly stepAnswer: (reported: Reported) => { readonly counted: string | undefined };
}

/** `gatedStep` over the suite's own helpers and constants. */
export function gatedStepOf({
  work,
  SPEC_FOUR,
  FOUR,
  running,
  checkoutOf,
  jobOf,
  lastStep,
  described,
  stepAnswer,
}: GatedSuite) {
  /**
   * The job's last step over the four passing checks of SPEC_FOUR, with test/gated-cli.ts in
   * front of each call of the real CLI, all under the run's one result grant: the first write
   * runs at once. Once it has ended and the second call waits, the row reads what is stored,
   * takes a mark of the stack's logs, ends the run's result grant in the brokers' database when
   * `endGrant` holds, and writes `release`, which lets the second call and every later one run.
   */
  async function gatedStep(name: string, checkRunId: number, endGrant: boolean): Promise<Gated> {
    const checkout = checkoutOf(name, SPEC_FOUR);
    const gates = join(work, "gates", name);
    mkdirSync(gates, { recursive: true });
    const step = lastStep(checkout, jobOf(checkout, checkRunId), "go-test-four-pass.jsonl", {
      dispatchCli: `${process.execPath} ${GATED_CLI} ${DISPATCH_CLI}`,
      env: { GATED_CLI_DIR: gates },
    });
    // The step's end, in words, which ends a wait for a file its gate will never write.
    const stepEnded = step.then(
      (reported) => `the step ended: ${JSON.stringify(reported)}`,
      (error: unknown) => `the step failed: ${String(error)}`
    );
    // The gate's file `file` once the gate has written it, whole: the directory is watched
    // before the one check, so a file written between the two is not missed, and the wait ends
    // with the step.
    const gateFile = async (file: string): Promise<string> => {
      const path = join(gates, file);
      const { promise, resolve, reject } = Promise.withResolvers<void>();
      const watcher = watch(gates, () => {
        if (existsSync(path)) resolve();
      });
      watcher.on("error", reject);
      if (existsSync(path)) resolve();
      void stepEnded.then((why) =>
        existsSync(path) ? resolve() : reject(new Error(`the gate wrote no ${file}: ${why}`))
      );
      try {
        await settled(`gate file ${file} to appear`, promise);
      } finally {
        watcher.close();
      }
      return readFileSync(path, "utf8").trim();
    };
    // The reads between the first call and the release run in one promise whose finally writes
    // `release` and waits for the step's end: a read that throws still lets each later call run
    // and end, so ci-report, the CLI and agent-secrets end with the row, and the throw is the
    // row's failure.
    const { firstExit, storedFirst, mark, grantsEnded } = await (async () => {
      const firstExit = await gateFile("1.exit");
      await gateFile("2.waiting");
      const storedFirst = described(await running().results(checkout.sha));
      const mark = running().logMark();
      const grantsEnded = endGrant ? await running().endResultGrants(checkRunId) : 0;
      return { firstExit, storedFirst, mark, grantsEnded };
    })().finally(async () => {
      writeFileSync(join(gates, "release"), "");
      await stepEnded;
    });
    const reported = await step;

    // Each later call was refused at the CONNECT, which a broker logs, or written, which
    // Dispatch logs; a log line is written as its call ends, which can be after the command that
    // made the call exits, so the row waits until the logs hold a line for each of the three
    // calls, whichever each was. Both rows reach that; the row's guard ends a wait that does not.
    const resultsPath = `/api/v1/projects/${running().project}/results`;
    const since = () => {
      const lines = running().linesSince(mark);
      return {
        refusals: lines.brokers.flat().filter((record) => record.message === REFUSAL_LINE),
        posts: lines.access.filter(
          (line) => line.includes(" method=POST ") && line.includes(` path=${resultsPath} `)
        ).length,
      };
    };
    const seen = await until(
      "a broker's refusal or Dispatch's write logged for each call after the first",
      () => {
        const logged = since();
        return logged.refusals.length + logged.posts >= FOUR.length - 1 && logged;
      }
    );
    return {
      sha: checkout.sha,
      firstExit,
      storedFirst,
      grantsEnded,
      code: reported.code,
      lines: outcomes(reported),
      grantEnd: reported.lines.map((line) => line.why.startsWith("GRANT_NOT_LIVE: ")),
      airlockWords: reported.lines.map((line) => line.why.includes(TUNNEL_REFUSED_407)),
      counted: stepAnswer(reported).counted,
      exits: FOUR.map((_, i) => {
        const exit = join(gates, `${i + 1}.exit`);
        return existsSync(exit) ? readFileSync(exit, "utf8").trim() : "none";
      }),
      refusals: seen.refusals,
      posts: seen.posts,
      stored: described(await running().results(checkout.sha)),
    };
  }

  return gatedStep;
}
