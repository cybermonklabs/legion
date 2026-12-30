import { messageFor } from "@legion/envoy-client/errors"

export const SOURCE_MAX_MS = 60_000

export interface CodexSourceReads {
  read<Value>(name: string, read: () => Promise<Value>): Promise<Value | undefined>
  tellDamaged(rollout: string): void
}

export function codexSourceReads(
  maxMs: number,
  warn: (text: string) => void = () => undefined,
): CodexSourceReads {
  const since = new Map<string, number>()
  const told = new Set<string>()
  const tellOnce = (name: string, text: string): void => {
    if (told.has(name)) return
    told.add(name)
    warn(text)
  }
  return {
    async read(name, read) {
      try {
        const value = await read()
        since.delete(name)
        return value
      } catch (error) {
        const first = since.get(name) ?? performance.now()
        since.set(name, first)
        if (performance.now() - first < maxMs) throw error
        tellOnce(
          name,
          `this Codex fork goes on without ${name}, which could not be read for ${maxMs / 1_000} seconds, so a message in it can show a second time — ${messageFor(error)}`,
        )
        return undefined
      }
    },
    tellDamaged: (rollout) =>
      tellOnce(
        rollout,
        `the start of the Codex rollout ${rollout} is damaged, so this Codex fork goes on without what lies behind it`,
      ),
  }
}
