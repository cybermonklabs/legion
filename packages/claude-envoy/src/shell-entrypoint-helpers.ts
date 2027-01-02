import { mkdtempSync } from "node:fs"
import { createServer, type Server } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { shellCommandFrom } from "@legion/contracts/agent-stream"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import type { ShellHostAdapter, ShellSessionState } from "@legion/envoy-client/shell-host"
import {
  createCommandScope,
  type RunningShellCommand,
  type ShellCommandOutcome,
} from "@legion/envoy-client/shell-host"
import type { ShellConfig } from "@legion/envoy-client/typed-shell"
import { until } from "@legion/test-fixtures/wait"

export const testCommands = new Map<string, RunningShellCommand>()
export const { executeCommand: executeShellCommand, stopAll: stopAllCommands } =
  createCommandScope(testCommands)

export function scratch(): string {
  return mkdtempSync(join(tmpdir(), "shell-entry-"))
}

export function alive(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return true
  } catch {
    return false
  }
}

export async function readChildPid(pidFile: string): Promise<number> {
  return until("child PID file", async () => {
    try {
      const pidStr = await Bun.file(pidFile).text()
      const pid = parseInt(pidStr.trim(), 10)
      return Number.isNaN(pid) ? undefined : pid
    } catch {
      return undefined
    }
  })
}

export async function awaitProcessExit(pid: number): Promise<void> {
  await until("child process exit", () => !alive(pid))
}

export const defaultShellConfig: ShellConfig = {
  shell: "/bin/sh",
  env: { ...process.env } as Record<string, string | undefined>,
}

export interface HostState {
  sessionId: string
  shuttingDown: boolean
  open: boolean
  current: boolean
  cwd: string
}

export function makeHostAdapter(
  hostState: HostState,
  callbacks?: {
    onCommandStarted?: ShellHostAdapter["onCommandStarted"]
    onCommandFinished?: ShellHostAdapter["onCommandFinished"]
    onReport?: ShellHostAdapter["onReport"]
    onContextInject?: ShellHostAdapter["onContextInject"]
  },
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: hostState.sessionId,
    isShuttingDown: () => hostState.shuttingDown,
    isSessionOpen: () => hostState.open,
    isSessionCurrent: () => hostState.current,
    getWorkingDirectory: () => hostState.cwd,
  }
  return {
    session,
    shellConfig: () => defaultShellConfig,
    ...(callbacks?.onCommandStarted !== undefined
      ? { onCommandStarted: callbacks.onCommandStarted }
      : {}),
    ...(callbacks?.onCommandFinished !== undefined
      ? { onCommandFinished: callbacks.onCommandFinished }
      : {}),
    ...(callbacks?.onReport !== undefined ? { onReport: callbacks.onReport } : {}),
    ...(callbacks?.onContextInject !== undefined
      ? { onContextInject: callbacks.onContextInject }
      : {}),
  }
}

export function fakeInboxServer(socketPath: string): { server: Server; listening: Promise<void> } {
  const { promise: listening, resolve: onListening } = Promise.withResolvers<void>()
  const server = createServer((conn) => {
    let buf = ""
    conn.setEncoding("utf8")
    conn.on("data", (chunk: string) => {
      buf += chunk
      let end = buf.indexOf("\n")
      while (end >= 0) {
        const line = buf.slice(0, end)
        buf = buf.slice(end + 1)
        const req = JSON.parse(line) as { id: string; kind: string; turn: string }
        if (req.kind === "stop") {
          conn.write(
            `${JSON.stringify({ id: req.id, ok: true, outcome: "stopped", withdrawn: [] })}\n`,
          )
        }
        end = buf.indexOf("\n")
      }
    })
  })
  server.listen(socketPath, () => {
    onListening()
  })
  return { server, listening }
}

export function deliveryFixture(overrides?: Partial<DispatchDelivery>): DispatchDelivery {
  return {
    resource: "comment",
    direct: true,
    id: "msg_fixture",
    attempt: 1,
    mode: "aside",
    replyFields: { target: "session:ses_fixture" },
    issueKey: null,
    body: "!ls",
    ...overrides,
  }
}

export function renderedFixture(
  actor: { readonly kind: string; readonly id: string },
  overrides?: { delivery?: Partial<DispatchDelivery> },
): RenderInboundResult {
  return {
    skip: false,
    content: "!ls",
    envelope: { source: "dispatch" },
    dispatchActor: actor,
    delivery: deliveryFixture(overrides?.delivery),
  }
}

export async function runTestShellLine(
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
    limitMs: options?.limitMs ?? 120_000,
    ...(options?.messageId !== undefined ? { messageId: options.messageId } : {}),
  })
}
