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

export interface CodexShellState {
  threadId(): string
  isShuttingDown(): boolean
  isThreadOpen(threadId: string): boolean
  isThreadCurrent(threadId: string): boolean
  workingDirectory(): string
}

export interface CodexShellCallbacks {
  /**
   * Inject the report into the model's next-turn context.  Called when the
   * command finishes and the session is still open.
   */
  onContextInject?(threadId: string, report: string, messageId: string): Promise<void>
  /**
   * Record the report to the agent stream so it appears in the live view.
   */
  onReport?(threadId: string, report: string, messageId: string): void
  onCommandStarted?(threadId: string, command: string): void
  warn?(text: string): void
}

export function createCodexShellAdapter(
  state: CodexShellState,
  callbacks?: CodexShellCallbacks,
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: state.threadId(),
    isShuttingDown: () => state.isShuttingDown(),
    isSessionOpen: (tid) => state.isThreadOpen(tid),
    isSessionCurrent: (tid) => state.isThreadCurrent(tid),
    getWorkingDirectory: () => state.workingDirectory(),
  }
  const viewer: ShellViewerState = {
    isAuthorizedViewer: (senderId, threadId) =>
      state.threadId() === threadId && senderId === threadId,
  }
  return {
    session,
    viewer,
    shellConfig: () => defaultCodexShellConfig(),
    onCommandStarted: (threadId, claim) => {
      callbacks?.onCommandStarted?.(threadId, claim.command)
    },
    onContextInject: callbacks?.onContextInject,
    onReport: callbacks?.onReport,
  }
}

function defaultCodexShellConfig(): ShellConfig {
  const shell = process.env.SHELL ?? "/bin/bash"
  const env: Record<string, string | undefined> = {}
  for (const [key, value] of Object.entries(process.env)) {
    env[key] = value
  }
  return { shell, env }
}

export async function runCodexShellCommand(
  adapter: ShellHostAdapter,
  threadId: string,
  body: string,
  options?: {
    readonly messageId?: string
    readonly senderId?: string
    readonly limitMs?: number
  },
): Promise<ShellCommandOutcome | undefined> {
  const command = shellCommandFrom(body)
  if (command === undefined) return undefined
  return executeShellCommand(adapter, threadId, command, body, {
    limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
    messageId: options?.messageId,
    senderId: options?.senderId,
  })
}

export function refuseCodexShellOnClose(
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
  getRunningCommand,
  stopAllCommands,
  stopSessionCommands,
  shellCommandMessage,
  shellCommandFrom,
  SHELL_COMMAND_LIMIT_MS,
  type ShellCommandOutcome,
  type ShellHostAdapter,
}
