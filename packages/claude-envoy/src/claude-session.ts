import type { Dirent } from "node:fs"
import { readdir, stat } from "node:fs/promises"
import { join, resolve } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"

export interface ClaudeSessionEnvironment {
  readonly ENVOY_SESSION_ID?: string | undefined
  readonly CLAUDE_CODE_SESSION_ID?: string | undefined
  readonly CLAUDE_PROJECT_DIR?: string | undefined
}

export function configuredValue(value: string | undefined): string | undefined {
  return value !== undefined && value.trim().length > 0 ? value : undefined
}

export function pluginDataDirectory(
  environment: Readonly<Record<string, string | undefined>>,
  host: "claude" | "codex",
): string | undefined {
  return host === "codex"
    ? (configuredValue(environment["PLUGIN_DATA"]) ??
        configuredValue(environment["CLAUDE_PLUGIN_DATA"]))
    : configuredValue(environment["CLAUDE_PLUGIN_DATA"])
}

export function configuredSessionId(environment: ClaudeSessionEnvironment): string | undefined {
  return (
    configuredValue(environment.ENVOY_SESSION_ID) ??
    configuredValue(environment.CLAUDE_CODE_SESSION_ID)
  )
}

export function claudeSessionId(environment: ClaudeSessionEnvironment): string {
  const id = configuredSessionId(environment)
  if (id !== undefined) return id
  throw new Error(
    "Envoy channel requires ENVOY_SESSION_ID or CLAUDE_CODE_SESSION_ID; Claude Code did not provide a session identity",
  )
}

export function transcriptSessionId(
  sessionId: string,
  environment: ClaudeSessionEnvironment,
): string {
  return sessionId === configuredValue(environment.ENVOY_SESSION_ID)
    ? claudeSessionId({ CLAUDE_CODE_SESSION_ID: environment.CLAUDE_CODE_SESSION_ID })
    : sessionId
}

export function claudeProjectDirectory(
  environment: ClaudeSessionEnvironment,
  fallback: string,
): string {
  return configuredValue(environment.CLAUDE_PROJECT_DIR) ?? fallback
}

export function claudeHostRecordsFile(configDir: string, sessionId: string): string {
  return resolve(configDir, `envoy-host-records-${sessionId}.ndjson`)
}

export function isNativeClaudeSessionId(sessionId: string): boolean {
  return /^[\w-]+$/.test(sessionId)
}

export function readClaudeProject<T>(
  projects: string,
  entry: Dirent,
  read: (project: string) => Promise<T>,
  confirmFileLink = true,
): Promise<T | undefined> | undefined {
  const directory = entry.isDirectory()
  if (!directory && !entry.isSymbolicLink()) return undefined
  const project = join(projects, entry.name)
  const result = read(project)
  if (directory || !confirmFileLink) return result
  return result.catch(async (error: unknown) => {
    if (!hasErrnoCode(error, "ENOTDIR")) throw error
    if ((await stat(project).catch(() => undefined))?.isFile()) return undefined
    throw error
  })
}

export async function findClaudeTranscript(
  configDir: string,
  sessionId: string,
  strict = false,
): Promise<string | undefined> {
  if (!isNativeClaudeSessionId(sessionId)) return undefined
  const projects = join(configDir, "projects")
  const directories = await readdir(projects, { withFileTypes: true }).catch(
    (error: NodeJS.ErrnoException) => {
      if (strict && error.code !== "ENOENT") throw error
      return []
    },
  )
  const filename = `${sessionId}.jsonl`
  const readTranscript = async (project: string): Promise<string | undefined> => {
    const path = join(project, filename)
    if ((await stat(path)).isFile()) return path
    if (strict) throw new Error("the native transcript is not a regular file")
    return undefined
  }
  let failure: unknown
  for (const entry of directories) {
    const transcript = readClaudeProject(projects, entry, readTranscript, strict)
    if (transcript === undefined) continue
    try {
      const path = await transcript
      if (path !== undefined) return path
    } catch (error) {
      const cause = error as NodeJS.ErrnoException
      if (!strict || cause.code === "ENOENT") continue
      failure ??= cause
    }
  }
  if (failure !== undefined) throw failure
  return undefined
}

type Delay = (ms: number, signal: AbortSignal) => Promise<void>

const defaultDelay: Delay = (ms, signal) => delay(ms, undefined, { signal })

export async function waitForTranscript(
  configDir: string,
  sessionID: string,
  signal: AbortSignal,
  pollMs = 100,
  pause: Delay = defaultDelay,
): Promise<string> {
  for (;;) {
    signal.throwIfAborted()
    const file = await findClaudeTranscript(configDir, sessionID)
    if (file !== undefined) return file
    await pause(pollMs, signal)
  }
}
