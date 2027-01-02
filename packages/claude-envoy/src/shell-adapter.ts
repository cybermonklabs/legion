import type { ShellHostAdapter, ShellSessionState } from "@legion/envoy-client/shell-host"
import { shellCommandMessage } from "@legion/envoy-client/typed-shell"
import { type HostEnvironment, hostProcessEnv, hostShellConfig } from "./host-process-env"

export interface ClaudeShellState {
  sessionId(): string
  isShuttingDown(): boolean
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
  callbacks: ClaudeShellCallbacks | undefined,
  hostEnv: HostEnvironment,
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: state.sessionId(),
    isShuttingDown: () => state.isShuttingDown(),
    isSessionOpen: (sid) => !state.isShuttingDown() && state.sessionId() === sid,
    isSessionCurrent: (sid) => state.isCurrent() && state.sessionId() === sid,
    getWorkingDirectory: () => state.workingDirectory(),
  }
  return {
    session,
    ...(callbacks?.warn === undefined ? {} : { warn: callbacks.warn }),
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

export function createClaudeShellHostAdapter(
  sessionId: () => string,
  stopping: () => boolean,
  directory: string,
  pid: number,
  show: (text: string) => Promise<unknown>,
): ShellHostAdapter {
  return createClaudeShellAdapter(
    {
      sessionId,
      isShuttingDown: stopping,
      isCurrent: () => !stopping(),
      workingDirectory: () => directory,
    },
    {
      async onContextInject(id, report) {
        if (stopping() || id !== sessionId()) throw new Error("the session closed before delivery")
        await show(shellCommandMessage(report))
      },
    },
    () => hostProcessEnv(pid),
  )
}
