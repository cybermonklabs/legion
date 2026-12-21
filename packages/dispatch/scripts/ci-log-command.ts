import { spawnSync } from "node:child_process";
import { accessSync, constants, statSync } from "node:fs";
import { isAbsolute } from "node:path";
import { fileURLToPath } from "node:url";

export interface CiLogCommand {
  readonly name:
    | "add-mask"
    | "endgroup"
    | "error"
    | "group"
    | "notice"
    | "remove-matcher"
    | "warning";
  readonly properties?: Readonly<Record<string, string>>;
  readonly message: string;
}

export interface CiLogStep {
  readonly CI_LOG_STEP_TOKEN_FILE?: string;
  readonly CI_LOG_STEP_SINK?: string;
  readonly CI_LOG_STEP_WRITER?: string;
}

export const ciLogStepVariables = [
  "CI_LOG_STEP_TOKEN_FILE",
  "CI_LOG_STEP_SINK",
  "CI_LOG_STEP_WRITER",
] as const;
let isolatedStep: CiLogStep | undefined;

function currentCiLogStep(): CiLogStep {
  return {
    CI_LOG_STEP_TOKEN_FILE: process.env.CI_LOG_STEP_TOKEN_FILE,
    CI_LOG_STEP_SINK: process.env.CI_LOG_STEP_SINK,
    CI_LOG_STEP_WRITER: process.env.CI_LOG_STEP_WRITER,
  };
}

export function isolateCiLogStep(): CiLogStep {
  isolatedStep ??= currentCiLogStep();
  for (const name of ciLogStepVariables) delete process.env[name];
  return isolatedStep;
}

const localWriter = fileURLToPath(
  new URL("../../../.github/scripts/ci-log-command", import.meta.url)
);

export function writeCiLogCommand(
  command: CiLogCommand,
  plainStream: "stdout" | "stderr" = "stderr",
  step: CiLogStep = currentCiLogStep()
): void {
  const guarded = Boolean(step.CI_LOG_STEP_TOKEN_FILE);
  const writer = guarded ? step.CI_LOG_STEP_WRITER : localWriter;
  if (writer === undefined || !isAbsolute(writer)) {
    throw new Error("ci-log-command: CI_LOG_STEP_WRITER must name an absolute executable file");
  }
  try {
    accessSync(writer, constants.X_OK);
    if (!statSync(writer).isFile()) throw new Error("not a file");
  } catch {
    throw new Error(
      `ci-log-command: ${guarded ? "CI_LOG_STEP_WRITER" : "local writer"} is not an executable file: ${writer}`
    );
  }
  const environment = { ...process.env };
  for (const name of ciLogStepVariables) {
    const value = step[name];
    if (value === undefined) delete environment[name];
    else environment[name] = value;
  }
  const done = spawnSync(
    writer,
    [
      command.name,
      ...Object.entries(command.properties ?? {}).map(([name, value]) => `${name}=${value}`),
    ],
    {
      input: command.message,
      encoding: "utf8",
      stdio: ["pipe", "ignore", "pipe"],
      env: environment,
    }
  );
  if (done.error !== undefined) {
    throw new Error(`ci-log-command: could not run ${writer}: ${done.error.message}`);
  }
  if (done.status !== 0) {
    throw new Error(
      done.stderr.trim() || `ci-log-command: ${writer} failed (${done.signal ?? done.status})`
    );
  }
  process[guarded ? "stderr" : plainStream].write(done.stderr);
}
