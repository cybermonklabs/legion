/** The worker's side of the stack's process control server (`e2e/harness-pool.ts`): reads
 *  `DISPATCH_E2E_CONTROL_PORT` from the worker's stack record through `harnessPort`
 *  (`e2e/harness-ports.ts`) and stops, kills, starts, restarts or restores the single server as A,
 *  or Dispatch A and B.
 *
 *  This lives in its own module rather than `e2e/harness-processes.ts` because `e2e/harness-ports.ts`
 *  imports `e2e/harness-processes.ts`, so readers of the stack record that need both live here
 *  without a cycle. */

import { harnessPort } from "./harness-ports";
import type { DispatchProcess } from "./harness-processes";

/** The stack's process control server port (`e2e/harness-pool.ts`), written into the stack's
 *  record whenever the pool owns its Dispatch server processes. */
export const controlPortVariable = "DISPATCH_E2E_CONTROL_PORT";

/** Options for `startProcess`. */
export interface StartProcessOptions {
  /** An absolute path to a web dist directory that overrides the process's initial build until
   *  `restoreProcesses` (or another `startProcess`) puts it back. */
  readonly webDist?: string;
}

/** A completed replacement of an actual serving process, on the runner's wall clock. */
export interface ProcessRestartReceipt {
  readonly target: DispatchProcess;
  readonly oldPid: number;
  readonly newPid: number;
  readonly port: number;
  readonly restartStartedAt: number;
  readonly stoppedAt: number;
  readonly startedAt: number;
  readonly healthyAt: number;
  readonly health: { readonly path: string; readonly status: 200 };
}

/** Reads `DISPATCH_E2E_CONTROL_PORT` from this worker's stack record through `harnessPort`, which
 *  refuses a value that is not a port number, or returns undefined when the stack runs no control
 *  server. No OS chooses this port: with it unset `controlOrigin` refuses every control request, so
 *  the refusal ends on who sets the variable rather than on `harnessPort`'s own last sentence. */
export function controlPort(env: NodeJS.ProcessEnv = process.env): number | undefined {
  const { port } = harnessPort(
    env,
    controlPortVariable,
    "The harness pool (e2e/harness-pool.ts) sets it for each stack whose Dispatch servers it owns."
  );
  return port === 0 ? undefined : port;
}

/** The control server's origin for this worker's stack, or a refusal naming why this run has none. */
function controlOrigin(env: NodeJS.ProcessEnv = process.env): string {
  if (env.DISPATCH_E2E_REUSE_SERVERS === "1") {
    throw new Error(
      "Cannot control Dispatch processes: " +
        "DISPATCH_E2E_REUSE_SERVERS=1 reuses servers started outside the harness pool."
    );
  }
  if (env.PLAYWRIGHT_BASE_URL) {
    throw new Error("Cannot control an external server named by PLAYWRIGHT_BASE_URL.");
  }
  const port = controlPort(env);
  if (port !== undefined) return `http://127.0.0.1:${port}`;
  throw new Error(
    `Cannot control Dispatch processes: ${controlPortVariable} is unset for this stack; ` +
      "one-process mode also requires a harness-pool-owned server."
  );
}

async function postControl(
  path: string,
  body?: Readonly<Record<string, unknown>>
): Promise<Response> {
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
  return response;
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

/** Starts one Dispatch process (`a` or `b`) of this worker's stack again on its kept port, with an
 *  optional web dist override, and resolves once `/healthz` answers 200 and the proxy routes to it
 *  again. */
export async function startProcess(
  target: DispatchProcess,
  options?: StartProcessOptions
): Promise<void> {
  await postControl(
    `/start/${target}`,
    options?.webDist === undefined ? undefined : { webDist: options.webDist }
  );
}

/** Starts every stopped Dispatch process of this worker's stack and restarts any process serving a
 *  web dist override back onto the build the run gave it. Does nothing when both already run as
 *  given. */
export async function restoreProcesses(): Promise<void> {
  await postControl("/restore");
}

/** Replaces every serving Dispatch process after the final setup write, retaining its database,
 *  fakes, build and port. All old processes exit before any replacement starts. */
export async function restartProcesses(): Promise<readonly ProcessRestartReceipt[]> {
  return (await (await postControl("/restart")).json()) as ProcessRestartReceipt[];
}
