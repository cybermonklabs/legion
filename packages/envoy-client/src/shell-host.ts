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

export type ShellRefusalReason = "busy" | "shutdown" | "moved" | "stale" | "unauthorized";

export interface ShellSessionState {
  readonly sessionId: string;
  isShuttingDown(): boolean;
  isSessionOpen(sessionId: string): boolean;
  isSessionCurrent(sessionId: string): boolean;
  getWorkingDirectory(): string;
}

export interface ShellViewerState {
  isAuthorizedViewer(senderId: string, sessionId: string): boolean;
}

export interface ShellHostAdapter {
  readonly session: ShellSessionState;
  readonly viewer: ShellViewerState;
  readonly shellConfig: () => ShellConfig;
  onCommandStarted?(sessionId: string, command: RunningShellCommand): void;
  onCommandFinished?(sessionId: string, command: string): void;
  /**
   * Called after the command finishes when the session is still open (the
   * result was not withheld).  Hosts use this to inject the report into the
   * model's context for the next turn — Claude Code calls `session.show()`,
   * Pi calls `pi.sendMessage` with `deliverAs: "nextTurn"`.
   */
  onContextInject?(sessionId: string, report: string, messageId: string): Promise<void>;
  /**
   * Called after the command finishes regardless of whether the session is
   * still open.  Hosts use this for agent-stream recording so the result
   * appears in the live view and conversation replay.
   */
  onReport?(sessionId: string, report: string, messageId: string): void;
}

export interface ShellCommandOutcome {
  readonly report: string;
  readonly refusal?: ShellRefusalReason;
  readonly result?: ShellCommandResult;
  /** True when the report was delivered into the model's next-turn context. */
  readonly injected?: boolean;
}

const runningCommands = new Map<string, RunningShellCommand>();

export function getRunningCommand(sessionId: string): RunningShellCommand | undefined {
  return runningCommands.get(sessionId);
}

export function checkShellRefusal(
  adapter: ShellHostAdapter,
  sessionId: string,
  line: string,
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

export function checkViewerAuthorization(
  adapter: ShellHostAdapter,
  senderId: string,
  sessionId: string,
): boolean {
  return adapter.viewer.isAuthorizedViewer(senderId, sessionId);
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
    /** Sender session id — checked against the viewer authorization. */
    readonly senderId?: string;
  },
): Promise<ShellCommandOutcome> {
  // Authorization: check the sender through the existing viewer path.
  if (
    options?.senderId !== undefined &&
    !adapter.viewer.isAuthorizedViewer(options.senderId, sessionId)
  ) {
    return {
      report: `The shell command was not sent: the sender is not an authorized viewer of this session.`,
      refusal: "unauthorized",
    };
  }

  const refusal = checkShellRefusal(adapter, sessionId, line);
  if (refusal !== undefined) {
    return { report: refusal.refusal, refusal: refusal.reason };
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
  try {
    result = await runShellCommand(command, {
      cwd,
      limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
      shellConfig: adapter.shellConfig(),
      started: (stop) => {
        claim.stop = stop;
        adapter.onCommandStarted?.(sessionId, claim);
      },
    });
    const handed = adapter.session.isSessionOpen(sessionId);
    const printed = shellCommandReport(line, result);
    report = handed ? printed : shellCommandWithheldReport(printed);
    // Record to agent stream regardless of whether session is still open.
    if (options?.messageId !== undefined) {
      adapter.onReport?.(sessionId, report, options.messageId);
    }
    // Inject into model's next-turn context only when the session is open
    // and the result was not withheld.
    if (handed && options?.messageId !== undefined && adapter.onContextInject !== undefined) {
      try {
        await adapter.onContextInject(sessionId, report, options.messageId);
        injected = true;
      } catch {
        // The host's context injection failed — the Dispatch reply still
        // carries the report, so the viewer sees it.
      }
    }
    adapter.onCommandFinished?.(sessionId, command);
  } finally {
    if (runningCommands.get(sessionId) === claim) runningCommands.delete(sessionId);
    finished.resolve();
  }

  return { report, result, injected };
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
