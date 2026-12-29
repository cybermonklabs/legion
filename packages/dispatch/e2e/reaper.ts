import { readFileSync, rmSync, statSync } from "node:fs";
import { dirname } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { endedHow } from "@legion/test-fixtures/child-ending";

import { type Cleanup, type ProcStat, procStat, readyLine } from "./harness-reaper";

const named = "e2e/reaper.ts";
const awaitBoundMs = 120_000;
const commandBoundMs = 120_000;
const needsBoundMs = 30_000;

interface Collaborators {
  readonly kill: (pid: number, signal: NodeJS.Signals) => void;
  readonly stat: (pid: number) => ProcStat | undefined;
  readonly filled: (path: string) => boolean;
  readonly run: (command: readonly string[]) => string | undefined;
  readonly pause: () => Promise<void>;
  readonly now: () => number;
}

interface Reaped {
  readonly killed: number;
  readonly leftAlone: number;
  readonly awaited: number;
  readonly ran: number;
  readonly notes: readonly string[];
}

function stillTheOne(machine: Collaborators, pid: number, start: string | undefined): boolean {
  const seen = machine.stat(pid);
  return start !== undefined && seen !== undefined && !seen.ended && seen.start === start;
}

async function reap(
  entries: readonly (readonly [string, Cleanup])[],
  machine: Collaborators
): Promise<Reaped> {
  const notes: string[] = [];

  let killed = 0;
  let leftAlone = 0;
  for (const [key, { group, start, reapGroupAfterLeaderExit }] of entries) {
    if (group === undefined) continue;
    const seen = machine.stat(group);
    if (start === undefined || (seen ? seen.start !== start : !reapGroupAfterLeaderExit)) {
      leftAlone += 1;
      notes.push(
        start === undefined
          ? `${key}: left alone, no start time was recorded for it`
          : seen === undefined
            ? `${key}: left alone, no process has its number now`
            : `${key}: left alone, its number now names a process that started at ${seen.start}, not ${start}`
      );
      continue;
    }
    try {
      machine.kill(-group, "SIGKILL");
      killed += 1;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ESRCH") {
        notes.push(`${key}: SIGKILL failed: ${(error as Error).message}`);
      }
    }
  }

  const awaited = entries.flatMap(([key, { awaits, start }]) =>
    awaits === undefined ? [] : [{ key, pid: awaits, start }]
  );
  const runs = () => awaited.filter(({ pid, start }) => stillTheOne(machine, pid, start));
  const deadline = machine.now() + awaitBoundMs;
  while (runs().length > 0 && machine.now() < deadline) {
    await machine.pause();
  }
  for (const { key, pid } of runs()) {
    try {
      machine.kill(pid, "SIGINT");
      notes.push(`${key}: process ${pid} still ran after ${awaitBoundMs / 1000} s; sent SIGINT`);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ESRCH") {
        notes.push(`${key}: process ${pid} still ran; SIGINT failed: ${(error as Error).message}`);
      }
    }
  }

  const needed = entries.flatMap(([key, { awaits, needs }]) =>
    awaits === undefined || needs === undefined ? [] : [{ key, needs }]
  );
  const missing = () => needed.filter(({ needs }) => !machine.filled(needs));
  const needsDeadline = machine.now() + needsBoundMs;
  while (missing().length > 0 && machine.now() < needsDeadline) {
    await machine.pause();
  }
  for (const { key, needs } of missing()) {
    notes.push(
      `${key}: ${needs} did not appear within ${needsBoundMs / 1000} s of its start's end`
    );
  }

  let ran = 0;
  for (const [key, { commands = [] }] of [...entries].reverse()) {
    for (const command of commands) {
      const why = machine.run(command);
      ran += 1;
      if (why !== undefined) notes.push(`${key}: \`${command.join(" ")}\` ${why}`);
    }
  }
  return { awaited: awaited.length, killed, leftAlone, notes, ran };
}

const realCollaborators: Collaborators = {
  filled: (path) => {
    try {
      return statSync(path).size > 0;
    } catch {
      return false;
    }
  },
  kill: (pid, signal) => process.kill(pid, signal),
  now: () => Date.now(),
  pause: async () => {
    await sleep(50);
  },
  run: ([file, ...args]) => {
    if (file === undefined) return "is empty";
    try {
      const result = Bun.spawnSync([file, ...args], {
        killSignal: "SIGKILL",
        maxBuffer: 1024 * 1024,
        stdio: ["ignore", "ignore", "pipe"],
        timeout: commandBoundMs,
      });
      const stderr = result.stderr.toString().trim();
      if (result.exitedDueToTimeout) {
        return `did not finish within ${commandBoundMs / 1000} s: ${stderr}`;
      }
      if (result.exitedDueToMaxBuffer) return `exceeded its output limit: ${stderr}`;
      if (result.exitCode === 0) return undefined;
      const ending = endedHow({ exitCode: result.exitCode, signalCode: result.signalCode ?? null });
      return `${ending}: ${stderr}`;
    } catch (error) {
      return error instanceof Error ? error.message : String(error);
    }
  },
  stat: procStat,
};

async function reapList(list: string, starter: string): Promise<void> {
  let entries: [string, Cleanup][] = [];
  try {
    entries = JSON.parse(readFileSync(list, "utf8")) as [string, Cleanup][];
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  if (entries.length === 0) return;
  const started = Date.now();
  const { awaited, killed, leftAlone, notes, ran } = await reap(entries, realCollaborators);
  process.stderr.write(
    `${named}: process ${starter} ended without stopping what it started; in ` +
      `${Date.now() - started} ms this sent SIGKILL to ${killed} process groups, left ` +
      `${leftAlone} alone, waited for ${awaited} starts under way and ran ${ran} commands, for ` +
      `${entries.length} entries (${entries.map(([key]) => key).join(", ")})\n` +
      notes.map((line) => `${named}: ${line}\n`).join("")
  );
}

if (import.meta.main) {
  const [list, starter] = process.argv.slice(2);
  if (list === undefined || starter === undefined) {
    process.stderr.write(`${named}: usage: bun e2e/reaper.ts <list> <pid>\n`);
    process.exit(2);
  }
  process.on("SIGPIPE", () => {});
  process.stdout.on("error", () => {});
  process.stderr.on("error", () => {});
  let ending = false;
  const end = (): void => {
    if (ending) return;
    ending = true;
    reapList(list, starter)
      .catch((error: unknown) => {
        process.stderr.write(
          `${named}: ${error instanceof Error ? (error.stack ?? error.message) : String(error)}\n`
        );
      })
      .finally(() => {
        rmSync(dirname(list), { force: true, recursive: true });
        process.exit(0);
      });
  };
  process.stdin.on("data", () => {});
  process.stdin.once("end", end);
  process.stdin.once("close", end);
  process.stdin.once("error", end);
  process.stdout.write(`${readyLine}\n`);
}
