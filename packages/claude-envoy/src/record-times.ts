export function timeOf(value: unknown): number | undefined {
  const parsed = typeof value === "string" ? Date.parse(value) : Number.NaN
  return Number.isFinite(parsed) ? parsed : undefined
}

export function dated(at: number | undefined): number | undefined {
  return at === undefined || at <= 0 ? undefined : at
}

export function when(at: number | undefined): { readonly at?: number } {
  return at === undefined ? {} : { at }
}
