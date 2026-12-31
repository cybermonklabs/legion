const RETRY_FIRST_MS = 1_000
const RETRY_MAX_MS = 60_000

interface Failed {
  readonly generation: string
  readonly failures: number
  readonly retryAt: number
}

export class ThreadStartBackoff {
  readonly #failed = new Map<string, Failed>()
  readonly #now: () => number

  constructor(now: () => number = () => performance.now()) {
    this.#now = now
  }

  forgetChanged(live: ReadonlyMap<string, { readonly generation: string }>): void {
    for (const [thread, failed] of this.#failed) {
      if (live.get(thread)?.generation !== failed.generation) this.#failed.delete(thread)
    }
  }

  mayStart(thread: string): boolean {
    const failed = this.#failed.get(thread)
    return failed === undefined || this.#now() >= failed.retryAt
  }

  ended(thread: string): void {
    this.#failed.delete(thread)
  }

  failed(thread: string, generation: string, startedAt: number): number {
    const now = this.#now()
    const before = this.#failed.get(thread)
    const failures =
      before === undefined || before.generation !== generation || now - startedAt > RETRY_MAX_MS
        ? 1
        : before.failures + 1
    const wait = Math.min(RETRY_FIRST_MS * 2 ** (failures - 1), RETRY_MAX_MS)
    this.#failed.set(thread, { failures, generation, retryAt: now + wait })
    return wait
  }
}
