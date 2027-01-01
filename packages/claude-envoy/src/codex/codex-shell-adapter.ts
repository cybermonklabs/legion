import { shellCommandFrom } from "@legion/contracts/agent-stream"
import {
  checkShellRefusal,
  executeShellCommand,
  getRunningCommand,
  SHELL_COMMAND_LIMIT_MS,
  type ShellCommandOutcome,
  type ShellHostAdapter,
  type ShellSessionState,
  stopAllCommands,
  stopSessionCommands,
} from "@legion/envoy-client/shell-host"
import type { ShellConfig } from "@legion/envoy-client/typed-shell"
import {
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandShutdownReport,
} from "@legion/envoy-client/typed-shell"

export interface CodexShellState {
  threadId(): string
  isShuttingDown(): boolean
  isThreadOpen(threadId: string): boolean
  isThreadCurrent(threadId: string): boolean
  workingDirectory(): string
}

export interface CodexShellCallbacks {
  onContextInject?(threadId: string, report: string, messageId: string): Promise<void>
  onReport?(threadId: string, report: string, messageId: string): void
  onCommandStarted?(threadId: string, command: string): void
  onCommandFinished?(threadId: string, command: string): void
  warn?(text: string): void
}

export function createCodexShellAdapter(
  state: CodexShellState,
  callbacks?: CodexShellCallbacks,
  hostEnv?: () => Readonly<Record<string, string | undefined>> | undefined,
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: state.threadId(),
    isShuttingDown: () => state.isShuttingDown(),
    isSessionOpen: (tid) => state.isThreadOpen(tid),
    isSessionCurrent: (tid) => state.isThreadCurrent(tid),
    getWorkingDirectory: () => state.workingDirectory(),
  }
  return {
    session,
    shellConfig: () => hostShellConfig(hostEnv),
    onCommandStarted: (threadId, claim) => {
      callbacks?.onCommandStarted?.(threadId, claim.command)
    },
    onCommandFinished: (threadId, command) => {
      callbacks?.onCommandFinished?.(threadId, command)
    },
    ...(callbacks?.onContextInject !== undefined
      ? { onContextInject: callbacks.onContextInject }
      : {}),
    ...(callbacks?.onReport !== undefined ? { onReport: callbacks.onReport } : {}),
  }
}

function hostShellConfig(
  hostEnv?: () => Readonly<Record<string, string | undefined>> | undefined,
): ShellConfig {
  const source = hostEnv !== undefined ? hostEnv() : process.env
  if (source === undefined) {
    throw new Error(
      "shell environment unavailable: could not read the host process environment from /proc",
    )
  }
  const shell = (source["SHELL"] as string | undefined) ?? "/bin/bash"
  const env: Record<string, string | undefined> = {}
  for (const [key, value] of Object.entries(source)) {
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
    readonly limitMs?: number
  },
): Promise<ShellCommandOutcome | undefined> {
  const command = shellCommandFrom(body)
  if (command === undefined) return undefined
  return executeShellCommand(adapter, threadId, command, body, {
    limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
    ...(options?.messageId !== undefined ? { messageId: options.messageId } : {}),
  })
}

export function refuseCodexShellOnClose(shuttingDown: boolean, body: string): string {
  return shuttingDown ? shellCommandShutdownReport(body) : shellCommandMovedReport(body)
}

export {
  checkShellRefusal,
  getRunningCommand,
  SHELL_COMMAND_LIMIT_MS,
  type ShellCommandOutcome,
  type ShellHostAdapter,
  shellCommandFrom,
  shellCommandMessage,
  stopAllCommands,
  stopSessionCommands,
}
