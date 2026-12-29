import { WORK_ROWS_MAX } from "./agent-work"

export interface ChildFollower {
  stop(): void
}

export class ChildFollowers {
  readonly #open: (id: string) => ChildFollower
  readonly #followers = new Map<string, ChildFollower>()

  constructor(open: (id: string) => ChildFollower) {
    this.#open = open
  }

  following(): string[] {
    return [...this.#followers.keys()]
  }

  follow(ids: Iterable<string>): void {
    const kept = new Set<string>()
    for (const id of ids) {
      if (kept.size === WORK_ROWS_MAX) break
      kept.add(id)
    }
    for (const [id, follower] of this.#followers) {
      if (kept.has(id)) continue
      this.#followers.delete(id)
      follower.stop()
    }
    for (const id of kept) {
      if (!this.#followers.has(id)) this.#followers.set(id, this.#open(id))
    }
  }

  stop(): void {
    const stopping = [...this.#followers.values()]
    this.#followers.clear()
    for (const follower of stopping) follower.stop()
  }
}
