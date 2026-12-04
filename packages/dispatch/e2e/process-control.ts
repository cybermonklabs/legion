/** The worker's side of the stack's two-process control server (`e2e/harness-pool.ts`): reads
 *  `DISPATCH_E2E_CONTROL_PORT` from the worker's stack record through `stackValue`
 *  (`e2e/harness-ports.ts`) and stops, starts or restores Dispatch A and B.
 *
 *  This lives in its own module rather than `e2e/harness-processes.ts` because `e2e/harness-ports.ts`
 *  imports `e2e/harness-processes.ts`, so readers of the stack record that need both live here
 *  without a cycle. */

import { stackValue } from "./harness-ports";
import { type DispatchProcess, harnessProcessCount } from "./harness-processes";

/** The stack's two-process control server port (`e2e/harness-pool.ts`), written into the stack's
 *  record in two-process mode so a row can stop, start or restore Dispatch A or B. */
export const controlPortVariable = "DISPATCH_E2E_CONTROL_PORT";

/** Options for `startProcess`. */
export interface StartProcessOptions {
  /** An absolute path to a web dist directory that overrides the process's initial build until
   *  `restoreProcesses` (or another `startProcess`) puts it back. */
  readonly webDist?: string;
}

/** Reads `DISPATCH_E2E_CONTROL_PORT` from this worker's stack record through `stackValue`, or
 *  returns undefined when the stack runs no control server. */
export function controlPort(env: NodeJS.ProcessEnv = process.env): number | undefined {
  const given = stackValue(env, controlPortVariable) ?? "";
  if (given === "") return undefined;
  const port = Number(given);
  if (!/^[1-9][0-9]{0,4}$/.test(given) || port > 65535) {
    throw new Error(`${controlPortVariable} must be a port number, not ${JSON.stringify(given)}.`);
  }
  return port;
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
