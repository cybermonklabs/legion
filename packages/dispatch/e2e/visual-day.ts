export const CLOCK_AFTER_SEED_MS = 60_000;

export const ROW_CLOCK_REACH_MS = CLOCK_AFTER_SEED_MS + 60_000;

export function utcDay(ms: number): string {
  return new Date(ms).toISOString().slice(0, 10);
}

export function midnightToSeedAfter(startedAt: number, seededAt: number): number | null {
  const reach = seededAt + ROW_CLOCK_REACH_MS;
  const day = utcDay(reach);
  return utcDay(startedAt) === day ? null : Date.parse(`${day}T00:00:00Z`);
}
