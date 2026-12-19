/** The time a transcript row's `timestamp` gives, undefined where it gives none. */
export function timeOf(value: unknown): number | undefined {
  const parsed = typeof value === "string" ? Date.parse(value) : Number.NaN
  return Number.isFinite(parsed) ? parsed : undefined
}

/** A time a record of a session gives, where it gives one: a reader reads an undated line at 0. */
export function dated(at: number | undefined): number | undefined {
  return at === undefined || at <= 0 ? undefined : at
}

/** `at` as the optional time of an event of the session's work (`AgentWork`). */
export function when(at: number | undefined): { readonly at?: number } {
  return at === undefined ? {} : { at }
}
