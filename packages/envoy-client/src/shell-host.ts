import type { ShellCommandResult, ShellConfig } from "./typed-shell";
import {
  runShellCommand,
  shellCommandBusyReport,
  shellCommandMovedReport,
  shellCommandReport,
  shellCommandShutdownReport,
  shellCommandStaleReport,
  shellCommandWithheldReport,
} from "./typed-shell";

export interface RunningShellCommand {
  readonly command: string;
  readonly finished: Promise<void>;
  stop: () => void;
}

export type ShellRefusalReason = "busy" | "shutdown" | "moved" | "stale";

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

export function checkShellRefusal(
  adapter: ShellHostAdapter,
  sessionId: string,
  line: string
): { readonly refusal: string; readonly reason: ShellRefusalReason } | undefined {
  if (adapter.session.isShuttingDown()) {
    return { refusal: shellCommandShutdownReport(line), reason: "shutdown" };
  }
  if (!adapter.session.isSessionCurrent(sessionId)) {
    return { refusal: shellCommandStaleReport(line), reason: "stale" };
  }
  if (!adapter.session.isSessionOpen(sessionId)) {
    return { refusal: shellCommandMovedReport(line), reason: "moved" };
  }
  const running = runningCommands.get(sessionId);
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
  }
): Promise<ShellCommandOutcome> {
  const refusal = checkShellRefusal(adapter, sessionId, line);
  if (refusal !== undefined) {
    return { report: refusal.refusal, refusal: refusal.reason, started: false };
  }

  const cwd = adapter.session.getWorkingDirectory();
  const finished = Promise.withResolvers<void>();
  const claim: RunningShellCommand = {
    command,
    finished: finished.promise,
    stop: () => {},
  };
  runningCommands.set(sessionId, claim);

  let report: string;
  let result: ShellCommandResult | undefined;
  let injected = false;
  let started = false;
  try {
    result = await runShellCommand(command, {
      cwd,
      limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
      shellConfig: adapter.shellConfig(),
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
      } catch {}
    }
    adapter.onCommandFinished?.(sessionId, command);
  } finally {
    if (runningCommands.get(sessionId) === claim) runningCommands.delete(sessionId);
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
  /** Wraps executeShellCommand, tracking live claim handles for this scope. */
  executeCommand: typeof executeShellCommand;
  /** Stops only the live claims this scope owns, leaving other scopes intact. */
  stopAll: () => void;
}

/**
 * Creates an instance-scoped command tracker.  Each extension instance
 * creates its own scope so that shutdown stops only the claims it owns.
 *
 * Claim handles are captured at the `onCommandStarted` callback and
 * released on `claim.finished`.  `stopAll` checks that the module map
 * still holds the same claim before stopping it, so a new claim that
 * races in after `finished.resolve()` is never killed by an old scope.
 */
export function createCommandScope(): CommandScope {
  const owned = new Map<string, RunningShellCommand>();
  return {
    executeCommand(adapter, sessionId, command, line, options) {
      const wrapped: ShellHostAdapter = {
        ...adapter,
        onCommandStarted(sid, claim) {
          owned.set(sid, claim);
          claim.finished.then(() => {
            if (owned.get(sid) === claim) owned.delete(sid);
          });
          adapter.onCommandStarted?.(sid, claim);
        },
      };
      return executeShellCommand(wrapped, sessionId, command, line, options);
    },
    stopAll() {
      for (const [sid, claim] of owned) {
        if (runningCommands.get(sid) === claim) {
          claim.stop();
        }
      }
      owned.clear();
    },
  };
}
