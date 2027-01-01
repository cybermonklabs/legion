import { randomUUID } from "node:crypto";
import { renameSync, rmSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";

export const SESSION_ID_PATH_SEGMENT = /^[A-Za-z0-9._-]{1,128}$/;
const PRIVATE_FILE = 0o600;

export const SESSION_VARIABLES = [
  "ENVOY_SESSION_ID",
  "CLAUDE_CODE_SESSION_ID",
  "DISPATCH_SESSION_ID",
  "CODEX_THREAD_ID",
] as const;

export function registeredCodexSession(
  env: Readonly<Record<string, string | undefined>>
): string | undefined {
  return env["AGENT_SESSION_OMP_ID"]?.trim() || undefined;
}

export function sessionStateRoot(env: Readonly<Record<string, string | undefined>>): string {
  // biome-ignore-start lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access
  const stateDir = env["DISPATCH_STATE_DIR"];
  if (stateDir) return stateDir;
  return join(env["XDG_STATE_HOME"] || join(homedir(), ".local", "state"), "dispatch");
  // biome-ignore-end lint/complexity/useLiteralKeys: see above
}

export function sessionDirectory(
  env: Readonly<Record<string, string | undefined>>,
  sessionId: string
): string {
  if (!SESSION_ID_PATH_SEGMENT.test(sessionId) || sessionId === "." || sessionId === "..") {
    throw new Error(
      `dispatch: the session id ${JSON.stringify(sessionId)} is not 1-128 letters, digits, ".", "_" or "-"`
    );
  }
  return join(sessionStateRoot(env), "sessions", sessionId);
}

export function writeAtomically(path: string, text: string): void {
  const temporary = `${path}.${process.pid}.${randomUUID()}.tmp`;
  try {
    writeFileSync(temporary, text, { mode: PRIVATE_FILE });
    renameSync(temporary, path);
  } catch (error) {
    rmSync(temporary, { force: true });
    throw error;
  }
}
