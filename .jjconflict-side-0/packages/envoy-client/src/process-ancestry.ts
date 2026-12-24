import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";

const MAX_ANCESTORS = 64;

const PARENT_LOOKUP_MS = 1_000;

function procParentPid(pid: number): number | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const parent = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]);
    return Number.isInteger(parent) ? parent : undefined;
  } catch {
    return undefined;
  }
}

function processTable(): ReadonlyMap<number, number> {
  const table = new Map<number, number>();
  try {
    const listing = execFileSync("ps", ["-Ao", "pid=,ppid="], {
      encoding: "utf8",
      killSignal: "SIGKILL",
      timeout: PARENT_LOOKUP_MS,
    });
    for (const line of listing.split("\n")) {
      const [, pid = "", parent = ""] = line.match(/^\s*(\d+)\s+(\d+)\s*$/) ?? [];
      if (pid !== "") table.set(Number(pid), Number(parent));
    }
  } catch {}
  return table;
}

export function isAncestor(candidate: string, pid: number = process.pid): boolean {
  let table: ReadonlyMap<number, number> | undefined;
  const parentPid = (child: number): number | undefined => {
    if (process.platform === "linux") return procParentPid(child);
    table ??= processTable();
    return table.get(child);
  };
  let current: number | undefined = pid;
  for (let step = 0; current !== undefined && current > 1 && step < MAX_ANCESTORS; step++) {
    if (String(current) === candidate) return true;
    current = parentPid(current);
  }
  return false;
}

function procCommand(pid: number): string | undefined {
  try {
    return readFileSync(`/proc/${pid}/comm`, "utf8").trim();
  } catch {
    return undefined;
  }
}

export interface ProcessReader {
  readonly command: (pid: number) => string | undefined;
  readonly parent: (pid: number) => number | undefined;
}

const PROC_READER: ProcessReader = { command: procCommand, parent: procParentPid };

export function nearestAncestorNamed(
  names: readonly string[],
  pid: number = process.pid,
  reader: ProcessReader = PROC_READER
): string | undefined {
  if (reader === PROC_READER && process.platform !== "linux") return undefined;
  let current: number | undefined = pid;
  for (let step = 0; current !== undefined && current > 1 && step < MAX_ANCESTORS; step++) {
    const command = reader.command(current)?.replace(/\.exe$/, "");
    if (command !== undefined && names.includes(command)) return command;
    current = reader.parent(current);
  }
  return undefined;
}
