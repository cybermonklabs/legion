import { existsSync, linkSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

type TurnSide = "head" | "main";

/** One run of a side. */
export interface TurnRun {
  readonly run: number;
  readonly set: string;
  readonly turn: number | null;
}

/** One side's turns in the directory the Job names. */
export interface Turns {
  readonly runs: readonly TurnRun[];
  readonly ready: () => Promise<void>;
  readonly take: (run: TurnRun) => Promise<void>;
  readonly pass: (run: TurnRun) => void;
  readonly abort: (error: unknown) => void;
}

/** How long a case in turns may take: every run of the schedule, both sides', which takes more
 *  than an hour where a case runs up to 100 paired timed turns, with room to spare. */
export const TURNS_TEST_TIMEOUT_MS = 120 * 60_000;

const TURN_WAIT_MS = 30 * 60_000;

const TURN_POLL_MS = 15;

/** The runs of a case that runs alone, `count` of them. */
export function soloRuns(count: number): TurnRun[] {
  return Array.from({ length: count }, (_, index) => ({ run: index + 1, set: "solo", turn: null }));
}

/** This invocation's turns, from the directory `DISPATCH_E2E_TURNS` names, or undefined without
 *  it. A side that cannot read its turns writes `abort` there, so the other side fails at once
 *  too. */
export function turnsFromEnvironment(env: NodeJS.ProcessEnv = process.env): Turns | undefined {
  const directory = env.DISPATCH_E2E_TURNS;
  if (!directory) return undefined;
  const side = env.DISPATCH_E2E_TURN_SIDE;
  try {
    if (side !== "head" && side !== "main") {
      throw new Error(
        `DISPATCH_E2E_TURN_SIDE must be head or main beside DISPATCH_E2E_TURNS, not ${JSON.stringify(side ?? null)}`
      );
    }
    return turnsIn(directory, side);
  } catch (error) {
    writeAbort(directory, `${side ?? "a side"}: ${messageOf(error)}`);
    throw error;
  }
}

function turnsIn(directory: string, side: TurnSide): Turns {
  const schedulePath = join(directory, "schedule");
  const turnPath = join(directory, "turn");
  const abortPath = join(directory, "abort");
  const sides = new Set<string>();
  const runs: TurnRun[] = [];
  const lines = readFileSync(schedulePath, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "");
  for (const [turn, line] of lines.entries()) {
    const words = line.trim().split(/\s+/);
    if (words.length !== 2) {
      throw new Error(
        `${schedulePath}: turn ${turn} reads ${JSON.stringify(line)}, not "<side> <set>"`
      );
    }
    const [named = "", set = ""] = words;
    sides.add(named);
    if (named === side) runs.push({ run: runs.length + 1, set, turn });
  }
  if (runs.length === 0) throw new Error(`${schedulePath} names no run of ${side}`);

  const indexOf = (run: TurnRun): number => {
    if (run.turn === null) {
      throw new Error(`${side}: run ${run.run} holds no turn of ${schedulePath}`);
    }
    return run.turn;
  };

  const until = async (pending: () => string | undefined): Promise<void> => {
    const deadline = performance.now() + TURN_WAIT_MS;
    for (;;) {
      if (existsSync(abortPath)) {
        const aborted = readFileSync(abortPath, "utf8").trim();
        throw new Error(`${side} stops, since ${abortPath} reads: ${aborted}`);
      }
      const waiting = pending();
      if (waiting === undefined) return;
      if (performance.now() >= deadline) {
        throw new Error(`${side} waited ${TURN_WAIT_MS / 60_000} min ${waiting}`);
      }
      await sleep(TURN_POLL_MS);
    }
  };

  return {
    abort: (error) => writeAbort(directory, `${side}: ${messageOf(error)}`),
    pass: (run) => {
      const temporary = join(directory, `turn.${side}.tmp`);
      writeFileSync(temporary, `${indexOf(run) + 1}\n`);
      renameSync(temporary, turnPath);
    },
    ready: async () => {
      writeFileSync(join(directory, `ready-${side}`), `${new Date().toISOString()}\n`);
      await until(() => {
        const missing = [...sides].filter(
          (named) => !existsSync(join(directory, `ready-${named}`))
        );
        if (missing.length === 0) return undefined;
        return `for ${missing.map((named) => `ready-${named}`).join(", ")} in ${directory}`;
      });
    },
    runs,
    take: async (run) => {
      const index = indexOf(run);
      await until(() => {
        const read = existsSync(turnPath)
          ? readFileSync(turnPath, "utf8").trim()
          : "nothing (no file)";
        if (read === String(index)) return undefined;
        if (/^\d+$/.test(read) && Number(read) > index) {
          throw new Error(
            `${side}: ${turnPath} reads ${read}, past turn ${index}, which it waits for`
          );
        }
        return `for turn ${index} in ${turnPath}, which reads ${read}`;
      });
    },
  };
}

function writeAbort(directory: string, message: string): void {
  const abortPath = join(directory, "abort");
  const written = join(directory, `abort.${process.pid}.tmp`);
  try {
    writeFileSync(written, `${message}\n`);
    linkSync(written, abortPath);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "EEXIST") return;
    throw new Error(`cannot write ${abortPath} (${messageOf(error)}) for: ${message}`);
  } finally {
    rmSync(written, { force: true });
  }
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}
