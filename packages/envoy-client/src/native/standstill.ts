const STILL_MS = 2 * 60_000;

export interface Standstill {
  readonly what: string;
  readonly since: number;
}

export interface Watched<S> {
  readonly still: S | undefined;
  readonly news?: { readonly kind: "stands" | "turns" | "moves"; readonly of: S } | undefined;
  readonly at?: number | undefined;
}

export function watch<S extends Standstill>(
  told: S | undefined,
  gravestFirst: readonly S[],
  now: number,
  isAtOnce: (wait: S) => boolean = () => false
): Watched<S> {
  const times = gravestFirst.map((wait) => wait.since + (isAtOnce(wait) ? 0 : STILL_MS));
  const index = times.findIndex((time) => time <= now);
  const found = gravestFirst[index];
  const next = Math.min(...(index === -1 ? times : times.slice(0, index)));
  const at = Number.isFinite(next) ? next : undefined;
  const still = found?.what === told?.what ? told : found;
  if (still === told) return { still, at };
  if (still !== undefined) {
    return { still, at, news: { kind: told === undefined ? "stands" : "turns", of: still } };
  }
  return { still, at, news: told && { kind: "moves", of: told } };
}
