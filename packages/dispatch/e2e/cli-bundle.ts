/** The `dispatch` command every row of a Playwright run starts (`runDispatch`,
 *  `e2e/dispatch-cli.ts`), bundled once for the run.
 *
 *  Each row starts the command as a fresh `bun` process under a HOME of its own. Started from its
 *  TypeScript entry, each such process resolves and compiles the command's modules, over 300 of
 *  them, before the command's own code runs. So `globalSetup` (`e2e/global-setup.ts`) bundles the
 *  entry once for the run with `bun build --target=bun`, into a directory of the run's own under
 *  the temporary directory, publishes the bundle's path in `cliBundleVariable`, which every worker
 *  inherits, and hands Playwright the function below that removes the directory and the variable
 *  when the run ends. Each start runs that one file and is still a fresh process with its row's
 *  own environment, arguments, working directory and standard input: it reads its configuration,
 *  its token and its session state from its own HOME and environment alone. The bundle's
 *  directory is no host plugin's `dist/`, so the command names itself as its TypeScript entry
 *  does, `dispatch/0.0.0-dev (source)` (`dispatchCommandUserAgent`,
 *  `packages/envoy-client/src/dispatch-cli.ts`).
 *
 *  Measured in a Legion pod on 2026-12-04, 12 starts of `dispatch artifact --help` each, each
 *  under a fresh HOME: the TypeScript entry, through a transpiler cache the run shared and had
 *  warmed, took 258-368 ms (median 308 ms); the bundle took 181-252 ms (median 216 ms) through that
 *  cache, 173-236 ms (213) with no cache named and 182-251 ms (209) with the cache turned off, and
 *  printed the same text. Bun runs a file it bundled for itself, whose first line is `// @bun`,
 *  without compiling it again (https://bun.com/docs/bundler#target), and wrote no cache entry for
 *  it, neither in a directory the run named nor in the row's HOME. So the run names no transpiler
 *  cache for the command: one would hold nothing.
 *
 *  The bundle holds the command's source as it stood when the run started: an edit to it reaches
 *  the next run, and in Playwright's UI mode the next re-run, which sets up again. A build that
 *  bun refuses stops the run's setup with bun's own words, before any row starts the command.
 *  Where the variable is unset, in a run of the stubbed layer alone or for a caller outside the
 *  runner, `cliScript` answers the TypeScript entry, and Bun compiles it as it starts, keeping its
 *  cache under the row's HOME, its default. `e2e/__tests__/cli-bundle.test.ts` builds the bundle
 *  as `globalSetup` does and holds it to the entry's answers. */
import { execFile } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";

const execFileAsync = promisify(execFile);

/** What this module's failures are prefixed with, as `e2e/global-setup.ts`'s lines are with its
 *  name. */
const named = "e2e/cli-bundle.ts";

/** The variable the run's bundle is published in, as the path of the file. `cliScript` reads it,
 *  and nothing else of the run does. */
export const cliBundleVariable = "DISPATCH_E2E_CLI_BUNDLE";

/** Bundles `entry`, the command's TypeScript entry, into a fresh directory of this run's own,
 *  publishes the bundle's path in `env`, and answers the function that takes the variable out
 *  again and removes the directory. A build that fails throws with what bun printed and leaves
 *  neither the directory nor the variable behind, since a setup that throws hands Playwright no
 *  function to remove them with. The entry is the caller's, so `e2e/__tests__/cli-bundle.test.ts`
 *  builds the bundle from the entry `globalSetup` builds it from. */
export async function openCliBundle(
  entry: string,
  env: NodeJS.ProcessEnv = process.env
): Promise<() => void> {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-e2e-cli-"));
  const bundle = join(directory, "dispatch.js");
  try {
    await execFileAsync("bun", ["build", "--target=bun", entry, "--outfile", bundle]);
  } catch (error) {
    rmSync(directory, { force: true, recursive: true });
    // A rejection of the promised `execFile` carries what the child printed, and its message
    // holds the command line and the child's stderr, where bun writes why it refused.
    const failure = error as Error & { stdout?: string };
    const printed = (failure.stdout ?? "").trim();
    throw new Error(
      `${named}: no row can start the dispatch command, since bundling ${entry} failed: ` +
        `${failure.message}${printed === "" ? "" : `\n${printed}`}`,
      { cause: error }
    );
  }
  const previous = env[cliBundleVariable];
  env[cliBundleVariable] = bundle;
  return () => {
    if (env[cliBundleVariable] === bundle) {
      if (previous === undefined) delete env[cliBundleVariable];
      else env[cliBundleVariable] = previous;
    }
    rmSync(directory, { force: true, recursive: true });
  };
}

/** The file `bun` starts for one `dispatch` command: the bundle the run published, or `entry`,
 *  the command's TypeScript entry, where it published none. An empty value counts as none. */
export function cliScript(entry: string, env: NodeJS.ProcessEnv = process.env): string {
  return env[cliBundleVariable] || entry;
}
