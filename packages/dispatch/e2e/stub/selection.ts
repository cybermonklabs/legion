/** What a run of `e2e/playwright.config.ts` wants of the stubbed layer, read once.
 *
 *  Three questions, and the config asks each of them exactly once:
 *
 *  - **Does this run hold a stubbed row?** A run that names a stub project does; so does a run
 *    that names no project at all, which runs every DEFAULT project of its mode, the stub
 *    projects (`stubProjectNames`, e2e/configurations.ts) among them. That is what decides
 *    whether the static file server is declared, and it is not idle bookkeeping: Playwright
 *    starts a `webServer` for every run of a config but a listing, whatever projects the run
 *    selects, and the containerised `visual` job of the full lane runs this config where there
 *    is no bun to start it with (`e2e/__tests__/stub-web-server.test.ts` holds both directions).
 *  - **Is this run the stubbed layer alone?** Then it reaches no server of the harness - no Go
 *    server, no Postgres, no fake listener - so there is nothing for the global setup to start:
 *    `globalSetup` reads this answer and returns before it makes a directory or starts a server
 *    (`e2e/global-setup.ts`). Every other run gets its stacks, so a person who wanted the
 *    harness and named a real-stack project still gets one.
 *  - **Are the stub projects declared at all?** The config leaves them out of a deployed run
 *    and out of two-process mode. It is not the first question's answer - a run naming
 *    `--project chromium` declares them and holds no stubbed row - but both are read here, so
 *    that neither a project declared with no server to answer it nor a server started for a
 *    project the config left out can arise from two readings disagreeing.
 *
 *  A deployed run (`PLAYWRIGHT_BASE_URL`, `bun run e2e:deployed`) holds no stubbed row whatever
 *  it names. The stubbed layer answers from builders against a build this checkout made, so
 *  running it against a deployed server would prove something about neither: the config leaves
 *  the stub projects out of such a run and declares no server for it.
 */
import { projectsOnCommandLine } from "../configurations";

/** Tells `globalSetup` to start nothing. The hook reads this same selection
 *  (`e2e/global-setup.ts`) and returns before it makes a directory or starts a server where the
 *  answer is yes, since a run of the stubbed layer alone reaches none of those servers. The
 *  reading that saw the command line writes this, so every later reading of the run answers
 *  what that line said: the hook's own, and every worker's, since a worker re-imports the
 *  config with Playwright's argv (`.../workerMain.js`) rather than the command line and would
 *  otherwise answer `false`. Setting it by hand is how a person runs this config with no
 *  harness started at all; it holds for the whole run, real-stack projects included, so a run
 *  that selects one of those and sets this addresses servers nothing started. */
export const stubOnlyVariable = "DISPATCH_E2E_STUB_ONLY";

/** What one run wants of the stubbed layer. */
export interface StubSelection {
  /** The config declares the stub projects for this run at all. */
  readonly declared: boolean;
  /** The run holds at least one stubbed row, so it is given the static file server. */
  readonly holdsStubRow: boolean;
  /** The run is the stubbed layer alone, so `globalSetup` starts no stack for it. */
  readonly onlyStub: boolean;
}

/** Reads the three questions above once, and writes `stubOnlyVariable` where the answer to the
 *  second is yes, so every worker of the run reads the same answer.
 *
 *  `projects` is the names of the stubbed layer's projects, and `processes` the run's Dispatch
 *  server count: two-process mode runs its own project list, which holds no stub project.
 *
 *  A `--project` value this cannot resolve - a `*` pattern, which Playwright expands against
 *  the config's own projects - is read as possibly naming any project: such a run may hold a
 *  stubbed row, so it gets the server, and it may hold a real-stack row, so `globalSetup` starts
 *  this run's stacks as it does for any other. */
export function stubSelection(options: {
  argv: readonly string[];
  env: NodeJS.ProcessEnv;
  processes: number;
  projects: readonly string[];
}): StubSelection {
  const { argv, env, processes, projects } = options;
  const deployed = (env.PLAYWRIGHT_BASE_URL ?? "") !== "";
  const named = projectsOnCommandLine(argv);
  const stubbed = projects.map((project) => project.toLowerCase());
  const unresolved = named.filter((project) => project.includes("*"));
  const declared = processes === 1 && !deployed;
  const holdsStubRow =
    declared &&
    (named.length === 0 ||
      unresolved.length > 0 ||
      named.some((project) => stubbed.includes(project)));
  const onlyStub =
    env[stubOnlyVariable] === "1" ||
    (declared &&
      named.length > 0 &&
      unresolved.length === 0 &&
      named.every((project) => stubbed.includes(project)));
  if (onlyStub) env[stubOnlyVariable] = "1";
  return { declared, holdsStubRow, onlyStub };
}
