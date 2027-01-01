export const QUEUE_RUN_MAX_MS = 30_000

export const RUN_SAVE_MAX_MS = 10_000

export const RUN_ID_MAX_MS = RUN_SAVE_MAX_MS + QUEUE_RUN_MAX_MS

export interface SavedRun {
  readonly at: number
  readonly digest: string
  readonly clientId?: string | undefined
}

export function uuidV7Time(id: string): number | undefined {
  if (id.length !== 36 || id[14] !== "7" || [8, 13, 18, 23].some((at) => id[at] !== "-")) {
    return undefined
  }
  const hex = `${id.slice(0, 8)}${id.slice(9, 13)}`
  for (const character of hex) {
    if (!"0123456789abcdefABCDEF".includes(character)) return undefined
  }
  return Number.parseInt(hex, 16)
}

export function claimRuns<Run extends SavedRun, Input>(
  runs: readonly Run[],
  inputs: readonly Input[],
  named: (input: Input) => {
    readonly digest: string
    readonly clientId: string | undefined
  },
): ReadonlyMap<Input, Run> {
  const claims = new Map<Input, Run>()
  const claimed = new Set<Run>()
  for (const input of inputs) {
    const { digest, clientId } = named(input)
    const madeAt = clientId === undefined ? undefined : uuidV7Time(clientId)
    if (madeAt === undefined) continue
    const same = runs.filter((run) => run.digest === digest && !claimed.has(run))
    const run =
      same.find((each) => each.clientId === clientId) ??
      same.findLast(
        ({ at, clientId: known }) =>
          known === undefined && madeAt >= at && madeAt <= at + RUN_ID_MAX_MS,
      )
    if (run === undefined) continue
    claimed.add(run)
    claims.set(input, run)
  }
  return claims
}
