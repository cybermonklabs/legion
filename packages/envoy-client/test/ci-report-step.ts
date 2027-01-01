import { cpSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import type { CIResultsStack, JobRun } from "./ci-results-stack";

const { PATH: SHELL_PATH = "" } = process.env;

export const DISPATCH_ENTRY = join(import.meta.dir, "..", "bin", "dispatch.ts");
export const DISPATCH_CLI = `${process.execPath} ${DISPATCH_ENTRY}`;

export interface ReportLine {
  readonly check: string;
  readonly test: string;
  readonly outcome: string;
  readonly exit: number | null;
  readonly result_id: string;
  readonly why: string;
}

export interface Reported {
  readonly code: number;
  readonly lines: ReportLine[];
  readonly stderr: string;
}

export interface Checkout {
  readonly dir: string;
  readonly sha: string;
}

export function git(home: string, cwd: string, ...args: string[]): string {
  const ran = Bun.spawnSync(
    [
      "git",
      "-c",
      "user.name=ACME CI",
      "-c",
      "user.email=ci@example.com",
      "-c",
      "commit.gpgsign=false",
      ...args,
    ],
    {
      cwd,
      env: {
        PATH: SHELL_PATH,
        HOME: home,
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_CONFIG_NOSYSTEM: "1",
      },
    }
  );
  if (ran.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${ran.stderr.toString()}`);
  return ran.stdout.toString();
}

export function commitSpec(home: string, dir: string, spec: string, message: string): string {
  cpSync(spec, join(dir, ".dispatch", "spec"), { recursive: true });
  git(home, dir, "init", "-q");
  git(home, dir, "add", "-A");
  git(home, dir, "commit", "-q", "-m", message);
  return git(home, dir, "rev-parse", "HEAD").trim();
}

export interface StepRun {
  readonly ciReport: string;
  readonly dir: string;
  readonly run: JobRun;
  readonly report: string;
  readonly job: string;
  readonly dispatchCli: string;
  readonly cliState: string;
  readonly dispatchUrl?: string;
  readonly env?: Readonly<Record<string, string>>;
}

export async function runStep(stack: CIResultsStack, step: StepRun): Promise<Reported> {
  const argv = [
    step.ciReport,
    "--dir",
    ".dispatch/spec",
    "--job",
    step.job,
    "--report",
    step.report,
    "--project",
    stack.project,
    "--dispatch-cli",
    step.dispatchCli,
  ];
  const child = Bun.spawn(
    stack.jobCommand(
      step.dispatchUrl === undefined ? argv : ["env", `DISPATCH_URL=${step.dispatchUrl}`, ...argv]
    ),
    {
      cwd: step.dir,
      env: {
        PATH: SHELL_PATH,
        HOME: step.cliState,
        DISPATCH_STATE_DIR: step.cliState,
        GITHUB_SHA: step.run.sha,
        ...(await stack.jobEnv(step.run)),
        ...step.env,
        ...bunCacheOff,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  const lines = stdout
    .split("\n")
    .filter((text) => text !== "")
    .map((text) => JSON.parse(text) as ReportLine);
  return { code, lines, stderr };
}

export function outcomes(reported: Reported): string[] {
  return reported.lines.map((line) => `${line.check} ${line.outcome} exit ${line.exit}`);
}
