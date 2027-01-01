import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import type { ShellCommandResult, ShellConfig } from "./typed-shell";
import {
  runShellCommand,
  shellCommandBusyReport,
  shellCommandEnvironmentRefusal,
  shellCommandMovedReport,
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
}

export interface ShellCommandOutcome {
  readonly report: string;
  readonly refusal?: ShellRefusalReason;
  readonly result?: ShellCommandResult;
  readonly injected?: boolean;
  readonly started: boolean;
}

const runningCommands = new Map<string, RunningShellCommand>();

export function getRunningCommand(sessionId: string): RunningShellCommand | undefined {
  return runningCommands.get(sessionId);
}

const managedShell = {
  reason: "managed",
  refusal:
    "The launcher runs shell commands for this session. The plugin did not run this command.",
} as const;

export function checkShellRefusal(
  adapter: ShellHostAdapter,
  sessionId: string,
  line: string,
  commands: ReadonlyMap<string, RunningShellCommand> = runningCommands
): { readonly refusal: string; readonly reason: ShellRefusalReason } | undefined {
  if (process.env[LAUNCHER_SOCKET_VARIABLE]) return managedShell;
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
  let injected = false;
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
    if (shellConfig.env[LAUNCHER_SOCKET_VARIABLE]) {
      return { report: managedShell.refusal, refusal: managedShell.reason, started: false };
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
    if (handed && options?.messageId !== undefined && adapter.onContextInject !== undefined) {
      try {
        await adapter.onContextInject(sessionId, report, options.messageId);
        injected = true;
      } catch (error) {
        process.stderr.write(
          `envoy: shell context inject failed — ${error instanceof Error ? error.message : String(error)}\n`
        );
      }
    }
    adapter.onCommandFinished?.(sessionId, command);
  } finally {
    if (commands.get(sessionId) === claim) commands.delete(sessionId);
    finished.resolve();
  }

  return { report, result, injected, started };
}

export function stopSessionCommands(sessionId: string): void {
  const running = runningCommands.get(sessionId);
  if (running !== undefined) {
    running.stop();
  }
}

export function stopAllCommands(): void {
  for (const [, running] of runningCommands) {
    running.stop();
  }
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
