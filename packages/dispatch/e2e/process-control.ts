/** The worker's side of the stack's two-process control server (`e2e/harness-pool.ts`): reads
 *  `DISPATCH_E2E_CONTROL_PORT` from the worker's stack record through `harnessPort`
 *  (`e2e/harness-ports.ts`) and stops, kills, starts or restores Dispatch A and B; and reads what
 *  each of them logged from the copy the harness keeps (`DISPATCH_E2E_PROCESS_LOG_DIR`).
 *
 *  This lives in its own module rather than `e2e/harness-processes.ts` because `e2e/harness-ports.ts`
 *  imports `e2e/harness-processes.ts`, so readers of the stack record that need both live here
 *  without a cycle. */

import { readFileSync } from "node:fs";
import { join } from "node:path";

import { harnessPort, stackValue } from "./harness-ports";
import { type DispatchProcess, harnessProcessCount } from "./harness-processes";
import { sql } from "./psql";

/** The stack's two-process control server port (`e2e/harness-pool.ts`), written into the stack's
 *  record in two-process mode so a row can stop, kill, start or restore Dispatch A or B. */
export const controlPortVariable = "DISPATCH_E2E_CONTROL_PORT";

/** The directory, in the stack's record in two-process mode, where the harness copies Dispatch
 *  A's and B's output as `dispatch-a.log` and `dispatch-b.log`, every restart of each appended
 *  to its one file (`e2e/harness-start.ts`, `processLogDir`). */
export const processLogVariable = "DISPATCH_E2E_PROCESS_LOG_DIR";

/** Options for `startProcess`. */
export interface StartProcessOptions {
  /** An absolute path to a web dist directory that overrides the process's initial build until
   *  `restoreProcesses` (or another `startProcess`) puts it back. */
  readonly webDist?: string;
  /** An absolute path to an envoy-dispatch that the process runs in place of the run's own, on
   *  the same database, port and settings, until `restoreProcesses` (or another `startProcess`)
   *  puts it back: another build of the server, such as one of `main`. */
  readonly binary?: string;
  /** A settle delay in whole milliseconds, from 1 to the longest a Go duration holds, that the
   *  process runs with in place of the run's own (run-server.sh's `DISPATCH_TEST_SETTLE_DELAY`,
   *  250 ms unless the run sets it) until `restoreProcesses` (or another `startProcess`) puts it
   *  back: how long its rooms wait after a live change before they settle, which stores every
   *  update a room holds. */
  readonly settleDelayMs?: number;
  /** Whether the process creates every element its block schema stages for the next version, a
   *  content shape this build reads and never creates among them (run-server.sh's
   *  `DISPATCH_TEST_CREATE_STAGED`, `pmdoc.CreateStagedForTest`), until `restoreProcesses` (or
   *  another `startProcess`) puts it back. It changes what that process's writes may create and
   *  nothing a reader is told: the schema both processes serve and every page's admission stay as
   *  they are. */
  readonly createStaged?: boolean;
  /** The period, a positive Go duration such as `"60s"`, that the process's creation hold judges a
   *  Legion daemon's declaration by in place of the daemons' own five minutes (run-server.sh's
   *  `DISPATCH_TEST_DECLARATION_PERIOD`), until `restoreProcesses` (or another `startProcess`)
   *  puts it back: a declaration no request renewed for two such periods counts as lapsed. */
  readonly declarationPeriod?: string;
  /** How often, a positive Go duration such as `"1s"`, the process stamps its row in the registry
   *  of live processes in place of the run's own (run-server.sh's
   *  `DISPATCH_TEST_PROCESS_HEARTBEAT`, five seconds unless the run sets it), until
   *  `restoreProcesses` (or another `startProcess`) puts it back. Its schema-admission re-check runs
   *  once a live window, three beats. */
  readonly processHeartbeat?: string;
}

/** Reads `DISPATCH_E2E_CONTROL_PORT` from this worker's stack record through `harnessPort`, which
 *  refuses a value that is not a port number, or returns undefined when the stack runs no control
 *  server. No OS chooses this port: with it unset `controlOrigin` refuses every control request, so
 *  the refusal ends on who sets the variable rather than on `harnessPort`'s own last sentence. */
export function controlPort(env: NodeJS.ProcessEnv = process.env): number | undefined {
  const { port } = harnessPort(
    env,
    controlPortVariable,
    "The harness pool (e2e/harness-pool.ts) sets it for each stack it starts in two-process mode."
  );
  return port === 0 ? undefined : port;
}

/** The control server's origin for this worker's stack, or a refusal naming why this run has none. */
function controlOrigin(env: NodeJS.ProcessEnv = process.env): string {
  const port = controlPort(env);
  if (port !== undefined) return `http://127.0.0.1:${port}`;
  if (env.DISPATCH_E2E_REUSE_SERVERS === "1") {
    throw new Error(
      `Cannot control Dispatch processes: ${controlPortVariable} is unset because ` +
        "DISPATCH_E2E_REUSE_SERVERS=1 reuses servers started outside the harness pool."
    );
  }
  if (harnessProcessCount !== 2) {
    throw new Error(
      `Cannot control Dispatch processes: ${controlPortVariable} is unset because this run is in ` +
        "one-process mode (DISPATCH_E2E_PROCESSES is not 2)."
    );
  }
  throw new Error(
    `Cannot control Dispatch processes: ${controlPortVariable} is unset for this stack.`
  );
}

async function postControl(path: string, body?: Readonly<Record<string, unknown>>): Promise<void> {
  const origin = controlOrigin();
  const init: RequestInit =
    body === undefined
      ? { method: "POST" }
      : {
          body: JSON.stringify(body),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        };
  const response = await fetch(`${origin}${path}`, init);
  if (!response.ok) {
    const detail = (await response.text()).trim();
    throw new Error(
      `Control request POST ${path} failed (${response.status})${detail ? `: ${detail}` : ""}`
    );
  }
}

/** Stops one Dispatch process (`a` or `b`) of this worker's stack through the stack's control
 *  server: the proxy routes around it first, then the process group receives SIGTERM and this
 *  resolves once it has exited. */
export async function stopProcess(target: DispatchProcess): Promise<void> {
  await postControl(`/stop/${target}`);
}

/** Kills one Dispatch process without draining its in-flight answers: the proxy routes around
 *  it first, its process group receives SIGKILL, and this resolves once it has exited. */
export async function killProcess(target: DispatchProcess): Promise<void> {
  await postControl(`/kill/${target}`);
}

/** Deletes the registry rows of Dispatch `target`, which `killProcess` ended, as its own
 *  deregister would have (`processes.deregisterStatement`). A killed process never deregisters,
 *  and the registry prunes its row only once its heartbeat is older than `processes.PruneAge`, so
 *  a later row of the run would still count it among the stack's processes
 *  (`e2e/schema-switch.multiprocess.e2e.ts` reads exactly two). It names the instance from the
 *  line the process's last start logged (`dispatch: registered this server process`). */
export async function deregisterKilledProcess(target: DispatchProcess): Promise<void> {
  const instance = registeredInstance(target);
  await sql(
    `with gone as (delete from server_processes where instance = '${instance}' returning instance),
      keywords as (delete from server_process_keyword_spec_vectors k using gone where k.instance = gone.instance),
      excerpts as (delete from server_process_excerpts_owed_by_document e using gone where e.instance = gone.instance)
    select count(*) from gone`
  );
}

/** The instance Dispatch `target` registered under at its last start, from the last
 *  `dispatch: registered this server process` line of its copied log (`processLogLines`). */
function registeredInstance(target: DispatchProcess): string {
  const registered = processLogLines(target)
    .map((line) =>
      /msg="dispatch: registered this server process" instance=([0-9a-f-]{36})(?:\s|$)/u.exec(line)
    )
    .filter((match) => match !== null)
    .at(-1);
  if (registered === undefined) {
    throw new Error(
      `Dispatch ${target.toUpperCase()} logged no registration, so its registry row cannot be named`
    );
  }
  return registered[1] as string;
}

/** Starts one Dispatch process (`a` or `b`) of this worker's stack again on its kept port, with an
 *  optional web dist, binary, settle delay, staged-creation, declaration-period or heartbeat
 *  override, and resolves once `/healthz` answers 200 and the proxy routes to it again. */
export async function startProcess(
  target: DispatchProcess,
  options?: StartProcessOptions
): Promise<void> {
  const body = {
    ...(options?.webDist === undefined ? {} : { webDist: options.webDist }),
    ...(options?.binary === undefined ? {} : { binary: options.binary }),
    ...(options?.settleDelayMs === undefined ? {} : { settleDelayMs: options.settleDelayMs }),
    ...(options?.createStaged === true ? { createStaged: true } : {}),
    ...(options?.declarationPeriod === undefined
      ? {}
      : { declarationPeriod: options.declarationPeriod }),
    ...(options?.processHeartbeat === undefined
      ? {}
      : { processHeartbeat: options.processHeartbeat }),
  };
  await postControl(`/start/${target}`, Object.keys(body).length === 0 ? undefined : body);
}

/** The file under `directory`, the harness's `processLogDir`, that Dispatch `target`'s output is
 *  copied to, every restart of it appended (`processLogVariable`). */
export function processLogFile(directory: string, target: DispatchProcess): string {
  return join(directory, `dispatch-${target}.log`);
}

/** Every line Dispatch `target` of this worker's stack has logged since the run started, across
 *  its restarts, as the harness copied it (`processLogVariable`). It refuses a run whose stack
 *  keeps no copy: one not in two-process mode, or servers started outside the harness pool. */
export function processLogLines(
  target: DispatchProcess,
  env: NodeJS.ProcessEnv = process.env
): string[] {
  const directory = stackValue(env, processLogVariable) ?? "";
  if (directory === "") {
    throw new Error(
      `Cannot read Dispatch ${target.toUpperCase()}'s log: ${processLogVariable} is unset; the ` +
        "harness pool (e2e/harness-pool.ts) sets it for each stack it starts in two-process mode."
    );
  }
  try {
    return readFileSync(processLogFile(directory, target), "utf8").split("\n");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw error;
  }
}

/** Starts every stopped Dispatch process of this worker's stack and restarts any process serving a
 *  web dist, binary or settle delay override back onto the build and settle delay the run gave
 *  it. Does nothing when both already run as given. */
export async function restoreProcesses(): Promise<void> {
  await postControl("/restore");
}
