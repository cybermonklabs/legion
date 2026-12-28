import { shellCommandFrom } from "@legion/contracts/agent-stream"
import {
  type ShellCommandOutcome,
  type ShellHostAdapter,
  type ShellSessionState,
  type ShellViewerState,
  checkShellRefusal,
  checkViewerAuthorization,
  executeShellCommand,
  getRunningCommand,
  stopAllCommands,
  stopSessionCommands,
  SHELL_COMMAND_LIMIT_MS,
} from "@legion/envoy-client/shell-host"
import type { ShellConfig } from "@legion/envoy-client/typed-shell"
import {
  shellCommandMessage,
  shellCommandShutdownReport,
  shellCommandMovedReport,
} from "@legion/envoy-client/typed-shell"

export interface ClaudeShellState {
  sessionId(): string
  isShuttingDown(): boolean
  isRelayOpen(): boolean
  isCurrent(): boolean
  workingDirectory(): string
}

export interface ClaudeShellCallbacks {
  /**
   * Inject the report into the model's next-turn context.  Called when the
   * command finishes and the session is still open (the result was not
   * withheld).  Claude Code implements this via `session.show()`.
   */
  onContextInject?(sessionId: string, report: string, messageId: string): Promise<void>
  /**
   * Record the report to the agent stream so it appears in the live view
   * and conversation replay.  Called after the command finishes regardless
   * of whether the session is still open.
   */
  onReport?(sessionId: string, report: string, messageId: string): void
  onCommandStarted?(sessionId: string, command: string): void
  onCommandFinished?(sessionId: string, command: string): void
  warn?(text: string): void
}

export function createClaudeShellAdapter(
  state: ClaudeShellState,
  callbacks?: ClaudeShellCallbacks,
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: state.sessionId(),
    isShuttingDown: () => state.isShuttingDown(),
    isSessionOpen: (sid) => state.isRelayOpen() && state.sessionId() === sid,
    isSessionCurrent: (sid) => state.isCurrent() && state.sessionId() === sid,
    getWorkingDirectory: () => state.workingDirectory(),
  }
  const viewer: ShellViewerState = {
    isAuthorizedViewer: (senderId, sessionId) =>
      state.sessionId() === sessionId && senderId === sessionId,
  }
  return {
    session,
    viewer,
    shellConfig: () => defaultClaudeShellConfig(),
    onCommandStarted: (sessionId, claim) => {
      callbacks?.onCommandStarted?.(sessionId, claim.command)
    },
    onCommandFinished: (_sessionId, command) => {
      callbacks?.onCommandFinished?.(_sessionId, command)
    },
    onContextInject: callbacks?.onContextInject,
    onReport: callbacks?.onReport,
  }
}

function defaultClaudeShellConfig(): ShellConfig {
  const shell = process.env.SHELL ?? "/bin/bash"
  const env: Record<string, string | undefined> = {}
  for (const [key, value] of Object.entries(process.env)) {
    env[key] = value
  }
  return { shell, env }
}

export type ShellCommandKind = "shell" | undefined

export function detectShellCommand(body: string): ShellCommandKind {
  return shellCommandFrom(body) !== undefined ? "shell" : undefined
}

export async function runClaudeShellCommand(
  adapter: ShellHostAdapter,
  sessionId: string,
  body: string,
  options?: {
    readonly messageId?: string
    readonly senderId?: string
    readonly limitMs?: number
  },
): Promise<ShellCommandOutcome | undefined> {
  const command = shellCommandFrom(body)
  if (command === undefined) return undefined
  return executeShellCommand(adapter, sessionId, command, body, {
    limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
    messageId: options?.messageId,
    senderId: options?.senderId,
  })
}

export function refuseShellOnClose(
  shuttingDown: boolean,
  body: string,
): string {
  return shuttingDown
    ? shellCommandShutdownReport(body)
    : shellCommandMovedReport(body)
}

export {
  checkShellRefusal,
  checkViewerAuthorization,
  executeShellCommand,
  getRunningCommand,
  stopAllCommands,
  stopSessionCommands,
  shellCommandMessage,
  shellCommandFrom,
  SHELL_COMMAND_LIMIT_MS,
  type ShellCommandOutcome,
  type ShellHostAdapter,
}
