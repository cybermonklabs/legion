import { readFileSync } from "node:fs";
import { join } from "node:path";

import { logFields } from "../scripts/dispatch-log-line";
import { harnessPort, stackValue } from "./harness-ports";
import { type DispatchProcess, harnessProcessCount } from "./harness-processes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

export const controlPortVariable = "DISPATCH_E2E_CONTROL_PORT";

export const processLogVariable = "DISPATCH_E2E_PROCESS_LOG_DIR";

export interface StartProcessOptions {
  readonly webDist?: string;
  readonly binary?: string;
  readonly settleDelayMs?: number;
}

export function controlPort(env: NodeJS.ProcessEnv = process.env): number | undefined {
  const { port } = harnessPort(
    env,
    controlPortVariable,
    "The harness pool (e2e/harness-pool.ts) sets it for each stack whose servers it can stop and start."
  );
  return port === 0 ? undefined : port;
}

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
        "one-process mode (DISPATCH_E2E_PROCESSES is not 2) on a server with test hooks."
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

export async function stopProcess(target: DispatchProcess): Promise<void> {
  await postControl(`/stop/${target}`);
}

export async function killProcess(target: DispatchProcess): Promise<void> {
  await postControl(`/kill/${target}`);
}

export async function deleteProcessRegistration(instance: string): Promise<void> {
  await sql(`with removed as (
      delete from server_processes where instance = ${sqlLiteral(instance)}::uuid
      returning instance
    ), ranks as (
      delete from server_process_rank_lock_order r using removed where r.instance = removed.instance
    ), keywords as (
      delete from server_process_keyword_spec_vectors k using removed where k.instance = removed.instance
    ), upkeep as (
      delete from server_process_search_upkeep s using removed where s.instance = removed.instance
    ), recording as (
      delete from server_process_session_recording r using removed where r.instance = removed.instance
    ), forms as (
      delete from server_process_version_forms f using removed where f.instance = removed.instance
    ), barriers as (
      delete from server_process_mergeable_barriers b using removed where b.instance = removed.instance
    )
    delete from server_process_excerpts_owed_by_document e using removed where e.instance = removed.instance`);
}

export async function deregisterKilledProcess(target: DispatchProcess): Promise<void> {
  await deleteProcessRegistration(registeredInstance(target));
}

export function registeredInstance(target: DispatchProcess): string {
  const instance = processLogLines(target)
    .flatMap((line) => {
      const fields = logFields(line);
      return fields?.message === "dispatch: registered this server process" &&
        typeof fields.instance === "string" &&
        /^[0-9a-f-]{36}$/u.test(fields.instance)
        ? [fields.instance]
        : [];
    })
    .at(-1);
  if (instance === undefined) {
    throw new Error(
      `Dispatch ${target.toUpperCase()} logged no registration, so its registry row cannot be named`
    );
  }
  return instance;
}

export async function startProcess(
  target: DispatchProcess,
  options?: StartProcessOptions
): Promise<void> {
  const body = {
    ...(options?.webDist === undefined ? {} : { webDist: options.webDist }),
    ...(options?.binary === undefined ? {} : { binary: options.binary }),
    ...(options?.settleDelayMs === undefined ? {} : { settleDelayMs: options.settleDelayMs }),
  };
  await postControl(`/start/${target}`, Object.keys(body).length === 0 ? undefined : body);
}

export function processLogFile(directory: string, target: DispatchProcess): string {
  return join(directory, `dispatch-${target}.log`);
}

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

export async function restoreProcesses(): Promise<void> {
  await postControl("/restore");
}

// For the last case on a stack (DISPATCH_E2E_TERMINAL_CASE=1): restores the stack as
// restoreProcesses does but leaves `stopped` stopped if the case stopped it, and ends the stack.
export async function restoreAfterTerminalCase(stopped: DispatchProcess): Promise<void> {
  await postControl(`/restore-terminal/${stopped}`);
}
