import { launcherSocketPath } from "./dispatch-launcher-identity";
import { LauncherSocket } from "./launcher-client";

export interface DeadlineTimer {
  schedule(ms: number, fn: () => void): { cancel(): void };
}

export const defaultDeadlineTimer: DeadlineTimer = {
  schedule(ms, fn) {
    const id = setTimeout(fn, ms);
    return { cancel: () => clearTimeout(id) };
  },
};

export class DeadlineExceeded extends Error {}

export function raceAbort<T>(p: Promise<T>, signal: AbortSignal): Promise<T> {
  if (signal.aborted) {
    p.catch(() => {});
    throw new DeadlineExceeded();
  }
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(new DeadlineExceeded());
    signal.addEventListener("abort", onAbort, { once: true });
    p.then(
      (v) => {
        signal.removeEventListener("abort", onAbort);
        resolve(v);
      },
      (e) => {
        signal.removeEventListener("abort", onAbort);
        reject(e);
      }
    );
  });
}

export const LAUNCHER_COMMAND_TIMEOUT_MS = 35_000;

export const PENDING_ADVICE =
  "the report is saved and the launcher will send it; end the turn without sending again";

export class LauncherTimeoutError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "LauncherTimeoutError";
  }
}

export function withTimeout<T>(
  promise: Promise<T>,
  ms: number,
  label: string,
  abort?: () => void,
  timerImpl: DeadlineTimer = defaultDeadlineTimer
): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const timer = timerImpl.schedule(ms, () => {
      abort?.();
      reject(new LauncherTimeoutError(`${label}: no answer in ${ms} ms`));
    });
    promise.then(
      (value) => {
        timer.cancel();
        resolve(value);
      },
      (error) => {
        timer.cancel();
        reject(error);
      }
    );
  });
}

export const VALUE_FLAGS = new Set(["--body", "--body-file", "--waiting-on", "--wake-at"]);

export function validateArgv(argv: readonly string[], known: ReadonlySet<string>): string[] {
  const problems: string[] = [];
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === undefined) continue;
    if (!arg.startsWith("--")) {
      problems.push("unexpected argument");
      continue;
    }
    if (arg.includes("=")) {
      const flagName = arg.slice(0, arg.indexOf("="));
      if (known.has(flagName)) {
        problems.push(`${flagName} does not accept =value`);
      } else {
        problems.push(`unknown flag: ${flagName}`);
      }
      continue;
    }
    if (!known.has(arg)) {
      problems.push(`unknown flag: ${arg}`);
      const next = argv[i + 1];
      if (next !== undefined && !next.startsWith("--")) i++;
      continue;
    }
    if (VALUE_FLAGS.has(arg)) {
      const next = argv[i + 1];
      if (next === undefined || next.startsWith("--")) {
        problems.push(`${arg} requires a value`);
      } else {
        i++;
      }
    }
  }
  return problems;
}

export interface LauncherCliIo {
  stdout(text: string): void;
  stderr(text: string): void;
  readonly fetchImpl?: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
  readonly sleepImpl?: (ms: number) => Promise<void>;
  readonly timerImpl?: DeadlineTimer;
  readonly readText?: (path: string) => string;
}

export function validateIdentityStrings(
  fields: { issue: string; attempt: string; binding_id: string; session: string },
  command: string,
  io: LauncherCliIo
): boolean {
  for (const [name, value] of Object.entries(fields)) {
    if (value.length === 0) {
      io.stderr(`dispatch ${command}: identity field ${name} is empty\n`);
      return false;
    }
  }
  return true;
}

export function connectSocket(
  env: Readonly<Record<string, string | undefined>>
): LauncherSocket | undefined {
  const path = launcherSocketPath(env);
  if (path === undefined) return undefined;
  const socket = new LauncherSocket(path);
  socket.connect();
  return socket;
}

export function errorCode(error: unknown): string | undefined {
  if (
    error instanceof Error &&
    "code" in error &&
    typeof error.code === "string" &&
    /^E[A-Z0-9_]{1,30}$/.test(error.code)
  )
    return error.code;
  if (error instanceof TypeError) return "TypeError";
  if (error instanceof RangeError) return "RangeError";
  return undefined;
}

export function errorSuffix(error: unknown): string {
  const code = errorCode(error);
  return code ? ` (${code})` : "";
}
