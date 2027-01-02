import type { ModContentBlock, ModTurnReason } from "./mod-protocol"
import type { MessageWriter } from "./mod-writer"

const HAND_OVER_MS = 2_000

const TAKE_BACK_MS = 2_000

const QUIET_TURN_MS = 8_000

interface CardKeeperOptions {
  readonly writer: Pick<MessageWriter, "handOver" | "isStopArmed" | "keepsCards" | "turn">
  readonly sleep: (ms: number, signal: AbortSignal) => Promise<boolean>
}

export interface CardKeeper {
  readonly cardKept: () => void
  readonly startsOver: () => void
  readonly stepBegins: () => void
  readonly toolCalled: (id: string) => void
  readonly stepEnded: (isWhole: boolean) => void
  readonly toolAnswered: (result: readonly ModContentBlock[]) => Promise<void>
  readonly turnEnds: (reason: ModTurnReason) => Promise<void>
  readonly turnEnded: () => void
}

export function createCardKeeper({ sleep, writer }: CardKeeperOptions): CardKeeper {
  const calls = new Set<string>()
  let isInStep = false
  let waiting: AbortController | undefined
  let handing: Promise<void> | undefined

  const stopWaiting = (): void => {
    waiting?.abort()
    waiting = undefined
  }

  const handOver = (): Promise<void> => {
    const over = new AbortController()
    const wait = sleep(HAND_OVER_MS, over.signal)
    const handed: Promise<void> = Promise.race([writer.handOver(), wait]).then(() => {
      over.abort()
      if (handing === handed) handing = undefined
    })
    handing = handed
    return handed
  }

  const handOverAfter = (ms: number): void => {
    stopWaiting()
    if (!writer.keepsCards()) return
    const wait = new AbortController()
    waiting = wait
    void sleep(ms, wait.signal).then(() => {
      if (wait.signal.aborted) return
      waiting = undefined
      void handOver()
    })
  }

  const watchTurn = (): void => {
    if (isInStep || calls.size > 0) stopWaiting()
    else handOverAfter(QUIET_TURN_MS)
  }

  const leaveTurn = (): void => {
    isInStep = false
    calls.clear()
  }

  return {
    cardKept() {
      if (waiting === undefined) watchTurn()
    },
    startsOver() {
      leaveTurn()
      watchTurn()
    },
    stepBegins() {
      isInStep = true
      watchTurn()
    },
    toolCalled: (id) => void calls.add(id),
    stepEnded(isWhole) {
      isInStep = false
      if (!isWhole) calls.clear()
      watchTurn()
    },
    async toolAnswered(result) {
      for (const { tool_use_id: id } of result) if (typeof id === "string") calls.delete(id)
      const isDue = writer.keepsCards() && !writer.isStopArmed()
      const handed = isDue ? handOver() : handing
      watchTurn()
      await handed
    },
    async turnEnds(reason) {
      leaveTurn()
      stopWaiting()
      if (reason !== "aborted") await (writer.keepsCards() ? handOver() : handing)
    },
    turnEnded() {
      if (writer.turn() === undefined) handOverAfter(TAKE_BACK_MS)
    },
  }
}
