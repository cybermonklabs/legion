import { goTrimSpace } from "@legion/contracts/go-blank";
import { canonicalRepo } from "@legion/contracts/repo";
import { machineID } from "./machine";

export type ExecFn = (
  file: string,
  args: string[],
  options: { readonly cwd: string; readonly signal: AbortSignal }
) => Promise<{ readonly stdout: string }>;

const OUTPUT_LIMIT_BYTES = 1024 * 1024;

function abortError(signal: AbortSignal): Error {
  return Object.assign(new Error("The operation was aborted", { cause: signal.reason }), {
    name: "AbortError",
    code: "ABORT_ERR",
  });
}

export const defaultExec: ExecFn = async (file, args, { cwd, signal }) => {
  const cmd = [file, ...args].join(" ");
  if (signal.aborted) throw Object.assign(abortError(signal), { cmd, stdout: "", stderr: "" });
  let child: Bun.Subprocess<"ignore", "pipe", "pipe">;
  try {
    child = Bun.spawn([file, ...args], {
      cwd,
      env: { ...process.env },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
  } catch (error) {
    throw Object.assign(error instanceof Error ? error : new Error(String(error)), {
      cmd,
      stdout: "",
      stderr: "",
      path: file,
      syscall: `spawn ${file}`,
      spawnargs: args,
    });
  }
  const out = child.stdout.getReader();
  const err = child.stderr.getReader();
  const kept = { stdout: [] as Uint8Array[], stderr: [] as Uint8Array[] };
  const text = (stream: keyof typeof kept) => Buffer.concat(kept[stream]).toString("utf8");
  const answer = Promise.withResolvers<{ readonly stdout: string }>();
  let done = false;
  const fail = (error: unknown) => {
    if (done) return;
    done = true;
    answer.reject(
      error instanceof Error
        ? Object.assign(error, { cmd, stdout: text("stdout"), stderr: text("stderr") })
        : error
    );
  };
  const stop = (why: unknown) => {
    if (done) return;
    fail(why);
    child.kill("SIGKILL");
    void out.cancel().catch(() => undefined);
    void err.cancel().catch(() => undefined);
  };
  const aborted = () => stop(abortError(signal));
  signal.addEventListener("abort", aborted, { once: true });
  const collect = async (stream: keyof typeof kept) => {
    const reader = stream === "stdout" ? out : err;
    let length = 0;
    for (let read = await reader.read(); !read.done; read = await reader.read()) {
      kept[stream].push(read.value.subarray(0, OUTPUT_LIMIT_BYTES - length));
      length += read.value.byteLength;
      if (length > OUTPUT_LIMIT_BYTES) {
        stop(
          Object.assign(new RangeError(`${stream} maxBuffer length exceeded`), {
            code: "ERR_CHILD_PROCESS_STDIO_MAXBUFFER",
          })
        );
        return;
      }
    }
  };
  Promise.all([collect("stdout"), collect("stderr"), child.exited]).then(() => {
    if (done) return;
    if (child.exitCode === 0) {
      done = true;
      answer.resolve({ stdout: text("stdout") });
      return;
    }
    const how =
      child.signalCode === null
        ? `exited ${child.exitCode}`
        : `was killed by signal ${child.signalCode}`;
    fail(
      Object.assign(new Error(`${file} ${how}`), {
        code: child.exitCode,
        signal: child.signalCode,
        killed: false,
      })
    );
  }, stop);
  try {
    return await answer.promise;
  } finally {
    signal.removeEventListener("abort", aborted);
  }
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
