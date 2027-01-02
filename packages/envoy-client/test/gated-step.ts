import { existsSync, mkdirSync, readFileSync, watch, writeFileSync } from "node:fs";
import { join } from "node:path";
import { settled, until } from "@legion/test-fixtures/wait";
import { type Checkout, DISPATCH_CLI, outcomes, type Reported } from "./ci-report-step";
import type { CIResultsStack, JobRun, StoredResult } from "./ci-results-stack";

const GATED_CLI = join(import.meta.dir, "gated-cli.ts");
const REFUSAL_LINE = "broker: answer refused";
const TUNNEL_REFUSED_407 =
  "AIRLOCK_TUNNEL_REFUSED: the airlock proxy refused the connection (407 Proxy Authentication Required); nothing was sent to Dispatch";

export interface Gated {
  readonly sha: string;
  readonly firstExit: string;
  readonly storedFirst: string[];
  readonly grantsEnded: number;
  readonly code: number;
  readonly lines: string[];
  readonly grantEnd: boolean[];
  readonly airlockWords: boolean[];
  readonly counted: string | undefined;
  readonly exits: string[];
  readonly refusals: Record<string, unknown>[];
  readonly posts: number;
  readonly stored: string[];
}

export interface GatedSuite {
  readonly work: string;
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
  async function gatedStep(name: string, checkRunId: number, endGrant: boolean): Promise<Gated> {
    const checkout = checkoutOf(name, SPEC_FOUR);
    const gates = join(work, "gates", name);
    mkdirSync(gates, { recursive: true });
    const step = lastStep(checkout, jobOf(checkout, checkRunId), "go-test-four-pass.jsonl", {
      dispatchCli: `${process.execPath} ${GATED_CLI} ${DISPATCH_CLI}`,
      env: { GATED_CLI_DIR: gates },
    });
    const stepEnded = step.then(
      (reported) => `the step ended: ${JSON.stringify(reported)}`,
      (error: unknown) => `the step failed: ${String(error)}`
    );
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
    const { firstExit, storedFirst, mark, grantsEnded } = await (async () => {
      const firstExit = await gateFile("1.exit");
      await gateFile("2.waiting");
      const storedFirst = described(await running().results(checkout.sha));
      const mark = await running().logMark();
      const grantsEnded = endGrant ? await running().endResultGrants(checkRunId) : 0;
      return { firstExit, storedFirst, mark, grantsEnded };
    })().finally(async () => {
      writeFileSync(join(gates, "release"), "");
      await stepEnded;
    });
    const reported = await step;
    await running().accessWritten();

    const resultsPath = `/api/v2/projects/${running().project}/spec-check-results`;
    const since = () => {
      const lines = running().linesSince(mark);
      return {
        refusals: lines.brokers.flat().filter((record) => record["message"] === REFUSAL_LINE),
        posts: lines.access.filter(
          (record) => record["method"] === "POST" && record["path"] === resultsPath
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
