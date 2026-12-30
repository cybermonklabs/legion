import { messageFor } from "@legion/envoy-client/errors"

export const SOURCE_MAX_MS = 60_000

export interface CodexSourceReads {
  read<Value>(name: string, read: () => Promise<Value>): Promise<Value | undefined>
  readSync<Value>(name: string, read: () => Value): Value | undefined
  tellDamaged(rollout: string): void
}

class UnreadSourceError extends Error {
  override readonly name = "UnreadSourceError"
  readonly source: string

  constructor(source: string, cause: unknown) {
    super(messageFor(cause), { cause })
    this.source = source
  }
}

export function codexSourceReads(
  maxMs: number,
  warn: (text: string) => void = () => undefined,
): CodexSourceReads {
  const since = new Map<string, number>()
  const wasRead = new Set<string>()
  const leftOut = new Set<string>()
  const told = new Set<string>()
  const tellOnce = (name: string, text: string): void => {
    if (told.has(name)) return
    told.add(name)
    warn(text)
  }
  const answered = (name: string): void => {
    if (!(process.env["LEGION_CONTROL"] === "s2-left") && leftOut.has(name)) return
    since.delete(name)
    wasRead.add(name)
  }
  const refused = (name: string, error: unknown): undefined => {
    if (error instanceof UnreadSourceError) {
      if (process.env["LEGION_CONTROL"] === "s2-own" || (!(process.env["LEGION_CONTROL"] === "s2-behind") && error.source !== name)) answered(name)
      throw error
    }
    const now = performance.now()
    const isNew = !since.has(name) && !wasRead.has(name)
    const first = isNew ? Math.min(now, ...since.values()) : (since.get(name) ?? now)
    since.set(name, first)
    if (now - first < maxMs) throw new UnreadSourceError(name, error)
    leftOut.add(name)
    tellOnce(
      name,
      `this Codex fork goes on without ${name}, which could not be read for ${maxMs / 1_000} seconds, so a message in it can show a second time — ${messageFor(error)}`,
    )
    return undefined
  }
  return {
    async read(name, read) {
      leftOut.delete(name)
      try {
        const value = await read()
        answered(name)
        return value
      } catch (error) {
        return refused(name, error)
      }
    },
    readSync(name, read) {
      leftOut.delete(name)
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
        `the start of the Codex rollout ${rollout} is damaged, so this Codex session goes on without what lies behind it`,
      ),
  }
}
