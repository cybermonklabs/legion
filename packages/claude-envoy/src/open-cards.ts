import { messageFor } from "@legion/envoy-client/errors"

const OPEN_CARDS_MAX = 8

export type SaveCard = () => Promise<void>

export interface OpenCards {
  readonly whileOpen: <T>(save: SaveCard | undefined, wait: () => Promise<T>) => Promise<T>
}

export function createOpenCards(stderr: (line: string) => void): OpenCards {
  const open = new Set<SaveCard>()
  const saveOldest = (): void => {
    for (const save of [...open].slice(0, -OPEN_CARDS_MAX)) {
      open.delete(save)
      save().catch((error: unknown) => {
        stderr(
          `envoy-channel: could not save an open card, whose frame stays unanswered — ${messageFor(error)}\n`,
        )
      })
    }
  }
  return {
    async whileOpen(save, wait) {
      if (save === undefined) return await wait()
      open.add(save)
      saveOldest()
      try {
        return await wait()
      } finally {
        open.delete(save)
      }
    },
  }
}
