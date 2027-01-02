import { shellCommandFrom } from "@legion/contracts/agent-stream";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import type { ShellCommandResult, ShellConfig } from "./typed-shell";
import {
  runShellCommand,
  shellCommandBusyReport,
  shellCommandEnvironmentRefusal,
  shellCommandMovedReport,
  shellCommandRefusal,
  shellCommandReport,
  shellCommandShutdownReport,
  shellCommandStaleReport,
  shellCommandStoppedReport,
  shellCommandWithheldReport,
} from "./typed-shell";

export interface RunningShellCommand {
  readonly command: string;
  readonly finished: Promise<void>;
  readonly stopStart: () => void;
  stop: () => void;
}

export type ShellRefusalReason =
  | "busy"
  | "environment"
  | "managed"
  | "shutdown"
  | "moved"
  | "stale"
  | "stopped";

export interface ShellSessionState {
  readonly sessionId: string;
  isShuttingDown(): boolean;
  isSessionOpen(sessionId: string): boolean;
  isSessionCurrent(sessionId: string): boolean;
  getWorkingDirectory(): string;
}

export interface ShellHostAdapter {
  readonly session: ShellSessionState;
  readonly shellConfig: () => ShellConfig;
  beforeExecute?(sessionId: string, line: string): Promise<void>;
  onCommandRegistered?(sessionId: string, command: RunningShellCommand): void;
  onCommandStarted?(sessionId: string, command: RunningShellCommand): void;
  onCommandFinished?(sessionId: string, command: string): void;
  onContextInject?(sessionId: string, report: string, messageId: string): Promise<void>;
  onReport?(sessionId: string, report: string, messageId: string): void;
  warn?(message: string): void;
}

export interface ShellCommandOutcome {
  readonly report: string;
  readonly refusal?: ShellRefusalReason;
  readonly result?: ShellCommandResult;
  readonly contextDelivered?: Promise<boolean>;
  readonly started: boolean;
}

const runningCommands = new Map<string, RunningShellCommand>();

function legacyWorker(env: Readonly<Record<string, string | undefined>>): boolean {
  return (
    env["LEGION_CODEX_THREAD_FILE"] !== undefined ||
    env["LEGION_CODEX_QUEUE_REMOTE"] !== undefined ||
    env["LEGION_CLAUDE_INBOX"] !== undefined
  );
}

export function terminalShellCommand(text: string): string | undefined {
  return legacyWorker(process.env) ? undefined : shellCommandFrom(text);
}

export function isCommandBody(text: string): boolean {
  return text.startsWith("/") || terminalShellCommand(text) !== undefined;
}

function managedShellRefusal(env: Readonly<Record<string, string | undefined>>, line: string) {
  const launcher = env[LAUNCHER_SOCKET_VARIABLE];
  if (!launcher && !legacyWorker(env)) return undefined;
  const why = launcher
    ? "the launcher runs shell commands for this session."
    : "the plugin cannot run shell commands in a managed worker.";
  return { reason: "managed", refusal: shellCommandRefusal(line, why) } as const;
}

export function checkShellRefusal(
  adapter: ShellHostAdapter,
  sessionId: string,
  line: string,
  commands: ReadonlyMap<string, RunningShellCommand>
): { readonly refusal: string; readonly reason: ShellRefusalReason } | undefined {
  const managed = managedShellRefusal(process.env, line);
  if (managed !== undefined) return managed;
  if (adapter.session.isShuttingDown()) {
    return { refusal: shellCommandShutdownReport(line), reason: "shutdown" };
  }
  if (!adapter.session.isSessionCurrent(sessionId)) {
    return { refusal: shellCommandStaleReport(line), reason: "stale" };
  }
  if (!adapter.session.isSessionOpen(sessionId)) {
    return { refusal: shellCommandMovedReport(line), reason: "moved" };
  }
  const running = commands.get(sessionId);
  if (running !== undefined) {
    return { refusal: shellCommandBusyReport(line, running.command), reason: "busy" };
  }
  return undefined;
}

export const SHELL_COMMAND_LIMIT_MS = 120_000;

export async function executeShellCommand(
  adapter: ShellHostAdapter,
  sessionId: string,
  command: string,
  line: string,
  options?: {
    readonly limitMs?: number;
    readonly messageId?: string;
  },
  commands: Map<string, RunningShellCommand> = runningCommands
): Promise<ShellCommandOutcome> {
  const refusal = checkShellRefusal(adapter, sessionId, line, commands);
  if (refusal !== undefined) {
    return { report: refusal.refusal, refusal: refusal.reason, started: false };
  }

  const cwd = adapter.session.getWorkingDirectory();
  const finished = Promise.withResolvers<void>();
  let stopped = false;
  const claim: RunningShellCommand = {
    command,
    finished: finished.promise,
    stopStart: () => {
      stopped = true;
    },
    stop: () => {},
  };
  commands.set(sessionId, claim);
  adapter.onCommandRegistered?.(sessionId, claim);

  let report: string;
  let result: ShellCommandResult | undefined;
  let contextDelivered = Promise.resolve(false);
  let started = false;
  try {
    if (adapter.beforeExecute !== undefined) {
      await adapter.beforeExecute(sessionId, line);
    }
    if (stopped) {
      return { report: shellCommandStoppedReport(line), refusal: "stopped", started: false };
    }
    const afterBefore = checkShellRefusal(adapter, sessionId, line, commands);
    if (afterBefore !== undefined && afterBefore.reason !== "busy") {
      return { report: afterBefore.refusal, refusal: afterBefore.reason, started: false };
    }
    let shellConfig: ShellConfig;
    try {
      shellConfig = adapter.shellConfig();
    } catch (error) {
      report = shellCommandEnvironmentRefusal(
        line,
        error instanceof Error ? error.message : String(error)
      );
      return { report, refusal: "environment", started: false };
    }
    const managed = managedShellRefusal(shellConfig.env, line);
    if (managed !== undefined) {
      return { report: managed.refusal, refusal: managed.reason, started: false };
    }
    result = await runShellCommand(command, {
      cwd,
      limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
      shellConfig,
      started: (stop) => {
        started = true;
        claim.stop = stop;
        adapter.onCommandStarted?.(sessionId, claim);
      },
    });
    const handed = adapter.session.isSessionOpen(sessionId);
    const printed = shellCommandReport(line, result);
    report = handed ? printed : shellCommandWithheldReport(printed);
    if (options?.messageId !== undefined) {
      adapter.onReport?.(sessionId, report, options.messageId);
    }
    const mid = options?.messageId;
    const inject = adapter.onContextInject;
    if (handed && mid !== undefined && inject !== undefined) {
      contextDelivered = Promise.resolve().then(async () => {
        if (!adapter.session.isSessionOpen(sessionId)) return false;
        try {
          await inject(sessionId, report, mid);
          return true;
        } catch (error) {
          const warning = `envoy: the agent did not receive the shell output — ${error instanceof Error ? error.message : String(error)}`;
          if (adapter.warn) adapter.warn(warning);
          else process.stderr.write(`${warning}\n`);
          return false;
        }
      });
    }
    adapter.onCommandFinished?.(sessionId, command);
  } finally {
    if (commands.get(sessionId) === claim) commands.delete(sessionId);
    finished.resolve();
  }

  return { report, result, contextDelivered, started };
}

export interface CommandScope {
  executeCommand: typeof executeShellCommand;
  getRunning: (sessionId: string) => RunningShellCommand | undefined;
  stopAll: () => Promise<void>;
}

const STOP_SETTLE_MS = 5_000;

export function createCommandScope(
  commands: Map<string, RunningShellCommand> = runningCommands
): CommandScope {
  const owned = new Map<string, RunningShellCommand>();
  return {
    executeCommand(adapter, sessionId, command, line, options) {
      const wrapped: ShellHostAdapter = {
        ...adapter,
        onCommandRegistered(sid, claim) {
          owned.set(sid, claim);
          claim.finished.then(() => {
            if (owned.get(sid) === claim) owned.delete(sid);
          });
          adapter.onCommandRegistered?.(sid, claim);
        },
      };
      return executeShellCommand(wrapped, sessionId, command, line, options, commands);
    },
    getRunning(sessionId: string) {
      const claim = owned.get(sessionId);
      return claim !== undefined && commands.get(sessionId) === claim ? claim : undefined;
    },
    async stopAll() {
      const settling: Promise<void>[] = [];
      for (const [sid, claim] of owned) {
        if (commands.get(sid) === claim) {
          claim.stopStart();
          claim.stop();
          settling.push(claim.finished);
        }
      }
      owned.clear();
      if (settling.length > 0) {
        const { promise: deadline, resolve: expire } = Promise.withResolvers<void>();
        const timer = setTimeout(expire, STOP_SETTLE_MS);
        timer.unref();
        try {
          await Promise.race([Promise.allSettled(settling), deadline]);
        } finally {
          clearTimeout(timer);
        }
      }
    },
  };
}
