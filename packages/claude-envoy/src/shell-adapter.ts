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

export interface ClaudeShellState {
  sessionId(): string
  isShuttingDown(): boolean
  isRelayOpen(): boolean
  isCurrent(): boolean
  workingDirectory(): string
}

export interface ClaudeShellCallbacks {
  onContextInject?(sessionId: string, report: string, messageId: string): Promise<void>
  onReport?(sessionId: string, report: string, messageId: string): void
  onCommandStarted?(sessionId: string, command: string): void
  onCommandFinished?(sessionId: string, command: string): void
  warn?(text: string): void
}

export function createClaudeShellAdapter(
  state: ClaudeShellState,
  callbacks?: ClaudeShellCallbacks,
  hostEnv?: () => Readonly<Record<string, string | undefined>> | undefined,
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: state.sessionId(),
    isShuttingDown: () => state.isShuttingDown(),
    isSessionOpen: (sid) => state.sessionId() === sid,
    isSessionCurrent: (sid) => state.isCurrent() && state.sessionId() === sid,
    getWorkingDirectory: () => state.workingDirectory(),
  }
  return {
    session,
    shellConfig: () => hostShellConfig(hostEnv),
    onCommandStarted: (sessionId, claim) => {
      callbacks?.onCommandStarted?.(sessionId, claim.command)
    },
    onCommandFinished: (_sessionId, command) => {
      callbacks?.onCommandFinished?.(_sessionId, command)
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
    readonly limitMs?: number
  },
): Promise<ShellCommandOutcome | undefined> {
  const command = shellCommandFrom(body)
  if (command === undefined) return undefined
  return executeShellCommand(adapter, sessionId, command, body, {
    limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
    ...(options?.messageId !== undefined ? { messageId: options.messageId } : {}),
  })
}

export function refuseShellOnClose(shuttingDown: boolean, body: string): string {
  return shuttingDown ? shellCommandShutdownReport(body) : shellCommandMovedReport(body)
}

export {
  checkShellRefusal,
  executeShellCommand,
  getRunningCommand,
  SHELL_COMMAND_LIMIT_MS,
  type ShellCommandOutcome,
  type ShellHostAdapter,
  shellCommandFrom,
  shellCommandMessage,
  stopAllCommands,
  stopSessionCommands,
}
