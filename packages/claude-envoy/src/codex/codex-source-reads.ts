import { messageFor } from "@legion/envoy-client/errors"

export const SOURCE_MAX_MS = 60_000

export interface CodexSourceReads {
  read<Value>(name: string, read: () => Promise<Value>): Promise<Value | undefined>
  readSync<Value>(name: string, read: () => Value): Value | undefined
  tellDamaged(rollout: string): void
}

export function codexSourceReads(
  maxMs: number,
  warn: (text: string) => void = () => undefined,
): CodexSourceReads {
  const since = new Map<string, number>()
  const wasRead = new Set<string>()
  const counted = new WeakSet<object>()
  const told = new Set<string>()
  const tellOnce = (name: string, text: string): void => {
    if (told.has(name)) return
    told.add(name)
    warn(text)
  }
  const answered = (name: string): void => {
    since.delete(name)
    wasRead.add(name)
  }
  const refused = (name: string, error: unknown): undefined => {
    const isObject = typeof error === "object" && error !== null
    if (!(process.env["LEGION_CONTROL"] === "v2-counted") && isObject && counted.has(error)) {
      answered(name)
      throw error
    }
    const now = performance.now()
    const isNew = !since.has(name) && !wasRead.has(name)
    const first = isNew ? Math.min(now, ...since.values()) : (since.get(name) ?? now)
    since.set(name, first)
    if (now - first < maxMs) {
      if (isObject) counted.add(error)
      throw error
    }
    tellOnce(
      name,
      `this Codex fork goes on without ${name}, which could not be read for ${maxMs / 1_000} seconds, so a message in it can show a second time — ${messageFor(error)}`,
    )
    return undefined
  }
  return {
    async read(name, read) {
      try {
        const value = await read()
        answered(name)
        return value
      } catch (error) {
        return refused(name, error)
      }
    },
    readSync(name, read) {
      try {
        const value = read()
        answered(name)
        return value
      } catch (error) {
        return refused(name, error)
      }
    },
    tellDamaged: (rollout) =>
      tellOnce(
        rollout,
        `the start of the Codex rollout ${rollout} is damaged, so this Codex fork goes on without what lies behind it`,
      ),
  }
}

export function sourceReadsBySession(
  maxMs: number,
  warn: (text: string) => void,
): (sessionId: string) => CodexSourceReads {
  const bySession = new Map<string, CodexSourceReads>()
  return (sessionId) => {
    const reads = (process.env["LEGION_CONTROL"] === "v2-session" ? [...bySession.values()][0] : bySession.get(sessionId)) ?? codexSourceReads(maxMs, warn)
    bySession.set(sessionId, reads)
    return reads
  }
}
