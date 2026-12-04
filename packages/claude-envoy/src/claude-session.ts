import { readdir, stat } from "node:fs/promises"
import { join } from "node:path"

export interface ClaudeSessionEnvironment {
  readonly ENVOY_SESSION_ID?: string | undefined
  readonly CLAUDE_CODE_SESSION_ID?: string | undefined
  readonly CLAUDE_PROJECT_DIR?: string | undefined
}

/** An environment value that is set and not blank, untrimmed; undefined otherwise. */
export function configuredValue(value: string | undefined): string | undefined {
  return value !== undefined && value.trim().length > 0 ? value : undefined
}

/** The session route Claude Code supplies, allowing a QA override, or undefined where it
 *  supplies none. The one place that spells the precedence: a caller that must have an id calls
 *  `claudeSessionId`, and one that acts as a session only where its shell names one — a
 *  command's broker trade, which writes under that session — reads it here. */
export function configuredSessionId(environment: ClaudeSessionEnvironment): string | undefined {
  return (
    configuredValue(environment.ENVOY_SESSION_ID) ??
    configuredValue(environment.CLAUDE_CODE_SESSION_ID)
  )
}

/** Resolve the session route that Claude Code supplies, allowing a QA override. */
export function claudeSessionId(environment: ClaudeSessionEnvironment): string {
  const id = configuredSessionId(environment)
  if (id !== undefined) return id
  throw new Error(
    "Envoy channel requires ENVOY_SESSION_ID or CLAUDE_CODE_SESSION_ID; Claude Code did not provide a session identity",
  )
}

/** The plugin process runs from its package root; Dispatch operations remain project-scoped. */
export function claudeProjectDirectory(
  environment: ClaudeSessionEnvironment,
  fallback: string,
): string {
  return configuredValue(environment.CLAUDE_PROJECT_DIR) ?? fallback
}

/** A native session id is safe as a transcript filename, not necessarily an Envoy route. */
export function isNativeClaudeSessionId(sessionId: string): boolean {
  return /^[\w-]+$/.test(sessionId)
}

/** Locate the native transcript. Strict readers distinguish a failed search from a fresh session. */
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
  let failure: unknown
  for (const directory of directories) {
    if (!directory.isDirectory() && !directory.isSymbolicLink()) continue
    const project = join(projects, directory.name)
    const path = join(project, `${sessionId}.jsonl`)
    try {
      const entry = await stat(path)
      if (entry.isFile()) return path
      if (strict) failure ??= new Error("the native transcript is not a regular file")
    } catch (error) {
      const cause = error as NodeJS.ErrnoException
      if (!strict || cause.code === "ENOENT") continue
      // A projects child may be a symlink to a file rather than a project directory.
      if (
        cause.code === "ENOTDIR" &&
        directory.isSymbolicLink() &&
        (await stat(project).catch(() => undefined))?.isFile()
      ) {
        continue
      }
      failure ??= cause
    }
  }
  if (failure !== undefined) throw failure
  return undefined
}
