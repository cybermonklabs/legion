/** Whether this run starts the real secrets broker and its dev OIDC issuer (`e2e/run-broker.sh`),
 * the pair `e2e/broker-approval.e2e.ts` drives an approval on. They are the only rows that cost a
 * second `go build` and a database of their own, so a run that cannot reach that spec starts
 * neither of them:
 *
 * - the spec seeds the row the Inbox lists on the fake broker, and only that row's `approve_url`
 *   points at a record on the real broker, so a run whose switch names another broker or none, and
 *   a deployed run, start neither (`e2e/harness-broker.ts`);
 * - the spec is not a `*.multiprocess.e2e.ts`, so only a one-process run selects it, and
 *   two-process mode starts neither (`e2e/harness-processes.ts`). `DISPATCH_E2E_SIGNIN=oidc` is
 *   two-process mode, so its own dev OIDC issuer and this one never run together;
 * - a `playwright test` command line whose positional filters all miss the spec's path starts
 *   neither, such as a run of `e2e/rich-list-tab.e2e.ts` alone (`filesOnCommandLine`,
 *   `e2e/configurations.ts`), and so does a line whose every `--project` is a wall-clock,
 *   view-switch timing, bus, stub or nesting-layout project (`clockProjectNames`,
 *   `viewAckTimingProjectNames`, `busProjectNames`, `stubProjectNames`,
 *   `nestingLayoutProjectName`), since none of those selects the spec. A line that
 *   names no file, a filter that matches the spec's path (`broker-approval`, `approval`, `e2e/`,
 *   `e2e/broker-approval.e2e.ts:118`), a `*` project and a user-interface session, which offers
 *   every file and project, each start both.
 *
 * The runner decides, once: the process whose argv is the `playwright test` command line. It
 * evaluates this module while it loads `e2e/playwright.config.ts`, before `globalSetup` starts a
 * stack and before a worker starts. It writes its answer to `DISPATCH_E2E_REAL_BROKER`, `1` or
 * `0`, over any value it inherited: a value an earlier run or a shell left says nothing of this
 * line. Every other process reads that variable and never its own argv. Playwright starts a
 * worker with no command line of its own but with the runner's environment, and each listener
 * `e2e/harness-start.ts` starts inherits the harness's environment. `0` starts neither row and
 * keeps both ports out of the collision check (`e2e/harness-ports.ts`). `1` leaves the answer to
 * the switch and the process count above, as it was in the runner. Any other value is refused.
 *
 * A process with neither a `playwright test` command line nor the variable starts both rows
 * whenever it starts the fake broker, as it starts every other row the table offers, and prints
 * their ports with the rest: `bun run dispatch:local` (`e2e/local-instance.ts`),
 * `e2e/harness-up.ts` and the docs' media harness (`docs/site/media/harness.ts`). A run against
 * servers `e2e/harness-up.ts` started reads the ports it printed, so a run that reaches the spec
 * finds the pair there, unless that harness was started with the variable at `0`; the spec's own
 * guard then fails each row and names both ports. `e2e/visual-run.sh` starts its harness so, and
 * starts neither: the one run it points at that harness names the `visual` and `visual-phone`
 * projects alone, which select `e2e/visual.e2e.ts` and never the spec.
 *
 * Like `e2e/harness-broker.ts`, any process may import this module: it writes nothing but that one
 * variable, and only in the runner.
 */

import { realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";

import {
  busProjectNames,
  clockProjectNames,
  type FileSelection,
  filesOnCommandLine,
  nestingLayoutProjectName,
  projectsOnCommandLine,
  stubProjectNames,
  viewAckTimingProjectNames,
} from "./configurations";
import { usesFakeBroker } from "./harness-broker";
import { harnessProcessCount } from "./harness-processes";

/** The runner's answer, which every other process of its run reads (above). */
export const realBrokerVariable = "DISPATCH_E2E_REAL_BROKER";

/** The spec the pair is started for. */
const brokerSpec = fileURLToPath(new URL("./broker-approval.e2e.ts", import.meta.url));

/** The projects that select no file of the spec: each of them selects its own files alone
 *  (`e2e/playwright.config.ts`). A name holding `*` is in no list, so a line naming one can reach
 *  the spec, as it can reach any project. */
const projectsWithoutTheSpec: readonly string[] = [
  ...clockProjectNames,
  ...viewAckTimingProjectNames,
  ...busProjectNames,
  ...stubProjectNames,
  nestingLayoutProjectName,
];

/** Whether a run whose command line keeps `files` and names `projects` can run a row of the spec.
 *  Playwright tests a filter against the path it found the file at, and this module's own URL
 *  may name that file through a symbolic link, so the file's real path is tried as well. */
function reachesTheSpec(files: FileSelection, projects: readonly string[]): boolean {
  if (files.userInterface) return true;
  if (projects.length > 0 && projects.every((name) => projectsWithoutTheSpec.includes(name))) {
    return false;
  }
  return files.keeps(brokerSpec) || files.keeps(realpathSync(brokerSpec));
}

/** This process's answer, read from `argv` and `env` as the module comment says, and written to
 *  `env` where `argv` is the runner's. */
function realBrokerSelection(argv: readonly string[], env: NodeJS.ProcessEnv): boolean {
  const possible = usesFakeBroker && harnessProcessCount === 1;
  const grouped = env.DISPATCH_E2E_GROUP_BROKER;
  if (grouped !== undefined) {
    if (grouped !== "0" && grouped !== "1") {
      throw new Error(
        `DISPATCH_E2E_GROUP_BROKER must be "0" or "1", not ${JSON.stringify(grouped)}`
      );
    }
    const answer = possible && grouped === "1";
    env[realBrokerVariable] = answer ? "1" : "0";
    return answer;
  }
  const files = filesOnCommandLine(argv);
  if (files !== undefined) {
    const answer = possible && reachesTheSpec(files, projectsOnCommandLine(argv));
    env[realBrokerVariable] = answer ? "1" : "0";
    return answer;
  }
  const handed = env[realBrokerVariable] ?? "";
  if (handed === "0") return false;
  if (handed === "" || handed === "1") return possible;
  throw new Error(
    `${realBrokerVariable} must be "1", "0" or unset, not ${JSON.stringify(handed)}. A ` +
      "`playwright test` run writes it for its workers and listeners from the files and projects " +
      "its command line selects (e2e/harness-real-broker.ts). Unset it, or set it to 0 to start " +
      "this harness without the real secrets broker and its dev OIDC issuer."
  );
}

export const usesRealBroker = realBrokerSelection(process.argv, process.env);
