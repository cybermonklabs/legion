import { goTrimSpace } from "@legion/contracts/go-blank";
import { canonicalRepo } from "@legion/contracts/repo";
import { machineID } from "./machine";

export type ExecFn = (
  file: string,
  args: string[],
  options: { readonly cwd: string; readonly signal: AbortSignal }
) => Promise<{ readonly stdout: string }>;

// Bun.spawn, not node:child_process: Bun 1.4.4's node:child_process reports a signal it names by
// number, such as a real-time signal, as exit 0, so a killed child would read as an answer.
// Bun.spawn's own default environment is the one the process started with, so the environment is
// copied as it is now, as node:child_process reads it.
export const defaultExec: ExecFn = async (file, args, { cwd, signal }) => {
  const child = Bun.spawn([file, ...args], {
    cwd,
    env: { ...process.env },
    signal,
    killSignal: "SIGKILL",
    stdin: "ignore",
    stdout: "pipe",
    stderr: "ignore",
  });
  const [stdout] = await Promise.all([new Response(child.stdout).text(), child.exited]);
  if (signal.aborted) {
    throw Object.assign(new Error("The operation was aborted", { cause: signal.reason }), {
      name: "AbortError",
      code: "ABORT_ERR",
    });
  }
  if (child.exitCode !== 0) {
    const how =
      child.signalCode === null
        ? `exited ${child.exitCode}`
        : `was killed by signal ${child.signalCode}`;
    throw new Error(`${file} ${how}`);
  }
  return { stdout };
};

const REMOTE_LOOKUP_MS = 5_000;

export const TMUX_PANE_LOOKUP_MS = 1_000;

export type DispatchHost = "omp" | "claude" | "codex";

export interface DispatchOrigin {
  readonly host?: DispatchHost;
  readonly machine?: string;
  readonly cwd: string;
  readonly tmux?: string;
  readonly pane?: string;
  readonly sessionId?: string;
  readonly sessionTitle?: string;
}

export type ExecFailure = "refused" | "timedOut";

export type ExecAttempt =
  | { readonly ok: true; readonly stdout: string }
  | { readonly ok: false; readonly failure: ExecFailure };

export async function tryExec(
  exec: ExecFn,
  file: string,
  args: string[],
  cwd: string,
  limitMs: number
): Promise<ExecAttempt> {
  const controller = new AbortController();
  const expired = Promise.withResolvers<null>();
  const timer = setTimeout(() => {
    controller.abort();
    expired.resolve(null);
  }, limitMs);
  try {
    const answer = await Promise.race([
      exec(file, args, { cwd, signal: controller.signal }),
      expired.promise,
    ]);
    if (answer === null) {
      return { failure: "timedOut", ok: false };
    }
    return { ok: true, stdout: answer.stdout };
  } catch {
    return { failure: "refused", ok: false };
  } finally {
    clearTimeout(timer);
  }
}

function parseRemoteList(stdout: string): ReadonlyMap<string, string> {
  const remotes = new Map<string, string>();
  for (const line of stdout.split("\n")) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    const match = trimmed.match(/^(\S+)\s+(\S+)/);
    const [, name, url] = match ?? [];
    if (name && url) remotes.set(name, url);
  }
  return remotes;
}

function selectRemoteUrl(remotes: ReadonlyMap<string, string>): string | null {
  const origin = remotes.get("origin");
  if (origin) return origin;
  const candidates = [...remotes.entries()].filter(([name]) => name !== "upstream");
  return candidates.length === 1 ? (candidates[0]?.[1] ?? null) : null;
}

const GITHUB_REMOTE_PATTERNS = [
  /^https:\/\/(?:[^@/\s]+@)?github\.com\/([^/]+)\/([^/]+?)(?:\.git)?\/?$/i,
  /^git@github\.com:([^/]+)\/([^/]+?)(?:\.git)?\/?$/i,
  /^ssh:\/\/git@github\.com\/([^/]+)\/([^/]+?)(?:\.git)?\/?$/i,
];

export function parseGitHubRemoteUrl(url: string): string | null {
  const trimmed = goTrimSpace(url);
  for (const pattern of GITHUB_REMOTE_PATTERNS) {
    const match = trimmed.match(pattern);
    if (match) return canonicalRepo(match[1] ?? "", match[2] ?? "");
  }
  return null;
}

export async function resolveCwdRepo(cwd: string, exec: ExecFn): Promise<string | null> {
  const remoteList = await tryExec(exec, "jj", ["git", "remote", "list"], cwd, REMOTE_LOOKUP_MS);
  if (remoteList.ok) {
    const url = selectRemoteUrl(parseRemoteList(remoteList.stdout));
    return url ? parseGitHubRemoteUrl(url) : null;
  }
  const originRemote = await tryExec(
    exec,
    "git",
    ["remote", "get-url", "origin"],
    cwd,
    REMOTE_LOOKUP_MS
  );
  return originRemote.ok ? parseGitHubRemoteUrl(originRemote.stdout) : null;
}

type OriginEnvironment = {
  readonly TMUX_PANE?: string;
} & Record<string, string | undefined>;

export async function resolveOrigin(
  env: OriginEnvironment,
  exec: ExecFn,
  cwd: string
): Promise<DispatchOrigin> {
  const origin: { -readonly [K in keyof DispatchOrigin]: DispatchOrigin[K] } = {
    cwd,
    machine: machineID(),
  };

  const pane = env.TMUX_PANE;
  if (pane) {
    const answer = await tryExec(
      exec,
      "tmux",
      ["display-message", "-p", "-t", pane, "#S:#I.#P #{pane_id}"],
      cwd,
      TMUX_PANE_LOOKUP_MS
    );
    const [target, paneId] = answer.ok ? answer.stdout.trim().split(" ") : [];
    if (target) origin.tmux = target;
    if (paneId) origin.pane = paneId;
  }

  return origin;
}
