import type { ShellHostAdapter, ShellSessionState } from "@legion/envoy-client/shell-host"
import { type HostEnvironment, hostShellConfig } from "../host-process-env"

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
  callbacks: CodexShellCallbacks | undefined,
  hostEnv: HostEnvironment,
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
    ...(callbacks?.warn === undefined ? {} : { warn: callbacks.warn }),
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
