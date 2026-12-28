/**
 * user-turn-state: persisted state for the dispatch subscriber's
 * handled attempts.
 *
 * Origin: MoveWindow plugins/claude-code-dispatch/src/user-turn-state.ts
 * Adapted to use only the dependencies available in the split package.
 *
 * The state file lives at turns/<session>.json under the plugin's state
 * directory. It persists:
 *   - handled: Set of attempt keys that have been accepted or refused
 *   - commands: Map of command keys to their receipt status
 *
 * On process restart, readUserTurnState loads the file so the subscriber
 * does not re-accept attempts that were already handled. The retained
 * request path in acceptUserTurn generates a new key only through
 * retained.request — a lost HTTP response retries on the next delivery
 * instead of stranding the attempt.
 */
import { readFileSync } from "node:fs";
import { mkdir, rename, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";

const TURNS_DIRECTORY = "turns";
const TURNS_FILE_SUFFIX = ".json";
const HANDLED_ATTEMPTS_MAX = 1_000;

export interface UserTurnStateFile {
  handled: string[];
  commands: [string, string][];
}

export function userTurnStateFile(stateDirectory: string, sessionId: string): string {
  return join(
    stateDirectory,
    TURNS_DIRECTORY,
    `${encodeURIComponent(sessionId)}${TURNS_FILE_SUFFIX}`,
  );
}

export function readUserTurnState(file: string): UserTurnStateFile {
  try {
    const raw = readFileSync(file, "utf8");
    const parsed = JSON.parse(raw);
    return {
      handled: Array.isArray(parsed.handled) ? parsed.handled : [],
      commands: Array.isArray(parsed.commands) ? parsed.commands : [],
    };
  } catch {
    return { handled: [], commands: [] };
  }
}

async function writeAtomicStateFile(file: string, contents: string): Promise<void> {
  await mkdir(dirname(file), { recursive: true, mode: 0o700 });
  const temporary = `${file}.${process.pid}.${crypto.randomUUID()}.tmp`;
  await writeFile(temporary, contents, { mode: 0o600 });
  await rename(temporary, file);
}

export interface UserTurnState {
  handled(key: string): boolean;
  handle(key: string): Promise<void>;
  idle(): Promise<void>;
}

export function userTurnState(file: string, restored: UserTurnStateFile): UserTurnState {
  const handled = new Set(restored.handled);
  let lastWrite: Promise<void> = Promise.resolve();
  let settled = lastWrite;

  const snapshot = (): string => {
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      commands: [],
    };
    return `${JSON.stringify(state)}\n`;
  };

  const write = (): Promise<void> => {
    const run = settled.then(() => writeAtomicStateFile(file, snapshot()));
    lastWrite = run;
    settled = run.catch(() => undefined);
    return run;
  };

  return {
    handled: (key) => handled.has(key),
    async handle(key) {
      handled.add(key);
      // Bound the set to prevent unbounded growth
      if (handled.size > HANDLED_ATTEMPTS_MAX) {
        const entries = [...handled];
        for (let i = 0; i < entries.length - HANDLED_ATTEMPTS_MAX; i++) {
          handled.delete(entries[i]!);
        }
      }
      await write();
    },
    async idle() {
      await settled;
    },
  };
}
