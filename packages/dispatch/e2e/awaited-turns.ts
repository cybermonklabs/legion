/**
 * Turn-taking between the two Playwright invocations that run one awaited-save case of
 * `e2e/backlink-count-pages.e2e.ts` at once: the head's and `main`'s,
 * each over its own server and database. They take turns run by run, so that no count work of
 * one side slows the other side's save.
 *
 * The Job names, per act, the turn directory in `DISPATCH_E2E_TURNS` and the side in
 * `DISPATCH_E2E_TURN_SIDE` (`head` or `main`), and writes two files there before either side
 * starts:
 *
 * - `schedule`: one line per turn, `<side> <set>`; for example forty lines `main spread-1` and
 *   `main spread-2`, then twenty pairs of `head paired` and `main paired`;
 * - `turn`: the index (from 0) of the turn now due, initially `0`.
 *
 * A side's runs are the schedule's lines naming it, in order. Once its preparation is done, a side
 * writes `ready-<side>` and waits for a `ready-` file of every side the schedule names. Before each
 * of its runs it waits until `turn` holds that run's index, and once the run is done it writes the
 * next index: a temporary file in the directory, renamed over `turn`. A side whose run or wait
 * fails writes `abort` with the error's message before it rethrows, and a side whose wait reads
 * `abort` fails at once with that message.
 *
 * Without `DISPATCH_E2E_TURNS` a case takes no turns and writes no file: it runs alone
 * (`soloRuns`). This module holds no row.
 */

import { existsSync, linkSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

/** The sides that take turns: the head's invocation and `main`'s. */
type TurnSide = "head" | "main";

/** One run of a side. */
export interface TurnRun {
  /** The side's own run number, from 1. */
  readonly run: number;
  /** The schedule's set the run belongs to (`spread-1`, `paired`, ...), or `solo` without turns. */
  readonly set: string;
  /** The run's index in the schedule, or null without turns. */
  readonly turn: number | null;
}

/** One side's turns in the directory the Job names. */
export interface Turns {
  /** The side's runs, in the schedule's order. */
  readonly runs: readonly TurnRun[];
  /** Writes `ready-<side>`, then waits for a `ready-` file of every side the schedule names. */
  readonly ready: () => Promise<void>;
  /** Waits until `turn` holds `run`'s index. */
  readonly take: (run: TurnRun) => Promise<void>;
  /** Writes the index after `run`'s to `turn`, once the run is done. */
  readonly pass: (run: TurnRun) => void;
  /** Writes `abort` with `error`'s message, unless a side wrote one first. */
  readonly abort: (error: unknown) => void;
}

/** How long a case in turns may take: every run of the schedule, both sides', which takes more
 *  than an hour where a case runs up to 100 paired timed turns, with room to spare. */
export const TURNS_TEST_TIMEOUT_MS = 120 * 60_000;

/** How long one wait lasts before it fails: no wait outlasts the whole schedule, and a wait fails
 *  within the case's own timeout (`TURNS_TEST_TIMEOUT_MS`), so its message names what it read. */
const TURN_WAIT_MS = 30 * 60_000;

/** How often a wait reads the turn directory. */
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

/** `side`'s turns in `directory`, whose `schedule` it reads now. */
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

  /** Reads the directory until `pending` answers undefined, where it answers what the wait waits
   *  for and what it read: fails at once where `abort` is there, with its message, and after
   *  `TURN_WAIT_MS` with what `pending` last answered. */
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
      // The other side writes the file this wait reads when its own step ends, which no event
      // here announces, so the wait reads the directory again after a short pause.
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

/** Writes `message` to the directory's `abort`, unless a side wrote it first: the first failure
 *  stays, since a later one is what the first caused. The message is written to a file of this
 *  side's own and then linked to `abort`, which fails where `abort` is there already, so a side
 *  that sees `abort` reads it whole. */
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
