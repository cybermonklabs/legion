import { MOD_POLL_HOLD_MS, type ModRequest } from "../hooks/mod-protocol"

export const MOD_AWAY_MS = MOD_POLL_HOLD_MS * 2

export interface HeldPoll {
  readonly answer: (requests: readonly ModRequest[]) => void
  readonly timer: ReturnType<typeof setTimeout>
}

interface Holder {
  name: string | undefined
  session: string | undefined
  apartSince: number | undefined
  lastPollAt: number
  wasAway: boolean
  isGivenUp: boolean
  readonly polls: Set<HeldPoll>
}

export type ModHolder = Readonly<Holder>

export interface ModPost {
  readonly isPoll: boolean
  readonly namesSession: boolean
}

export interface ModSeat {
  readonly holder: ModHolder
  readonly isConnected: () => boolean
  readonly admits: (mod: string, post: ModPost) => "admitted" | "dismissed" | "taken" | "unnamed"
  readonly missedTwoLooks: () => boolean
  readonly givesUp: () => void
  readonly hears: () => void
  readonly names: (session: string) => void
  readonly serves: (session: string | undefined) => void
  readonly shares: () => void
  readonly answersPolls: () => void
}

export function createModSeat(
  givenUp: () => void,
  stops: (this: void, timer: HeldPoll["timer"]) => void = (timer) => clearTimeout(timer),
): ModSeat {
  const nobody = (): Holder => ({
    name: undefined,
    session: undefined,
    apartSince: undefined,
    lastPollAt: 0,
    wasAway: false,
    isGivenUp: false,
    polls: new Set(),
  })
  let holder = nobody()
  let served: string | undefined
  let isShared = false

  const compare = (): void => {
    const { apartSince, session } = holder
    const isApart = isShared && served !== undefined && session !== undefined && session !== served
    holder.apartSince = isApart ? (apartSince ?? Date.now()) : undefined
  }

  const shares = (): void => {
    isShared = true
    compare()
  }

  const isConnected = (): boolean =>
    holder.polls.size > 0 || Date.now() - holder.lastPollAt < MOD_AWAY_MS

  const answersPolls = (): void => {
    for (const poll of holder.polls) {
      stops(poll.timer)
      poll.answer([])
    }
    holder.polls.clear()
  }

  const givesUp = (): void => {
    answersPolls()
    holder.isGivenUp = true
    holder = nobody()
    givenUp()
  }

  return {
    get holder() {
      return holder
    },
    isConnected,
    admits(mod, { isPoll, namesSession }) {
      const { apartSince, name } = holder
      const isOver = apartSince !== undefined && Date.now() - apartSince >= MOD_AWAY_MS
      if (name === mod) {
        if (!isPoll || !isOver) return "admitted"
        givesUp()
        return "dismissed"
      }
      if (name !== undefined) {
        shares()
        if (!isOver) return "taken"
      }
      if (!namesSession) return "unnamed"
      if (name !== undefined) givesUp()
      holder.name = mod
      return "admitted"
    },
    missedTwoLooks() {
      const { name, wasAway } = holder
      holder.wasAway = !isConnected()
      return name !== undefined && wasAway && holder.wasAway
    },
    givesUp,
    hears() {
      holder.lastPollAt = Date.now()
      holder.wasAway = false
    },
    names(session) {
      holder.session = session
      compare()
    },
    serves(session) {
      served = session
      compare()
    },
    shares,
    answersPolls,
  }
}
