export type CoverageEntry =
  | { readonly key: string; readonly row: string }
  | { readonly key: string; readonly reason: string };

export type Answer = { readonly row: string } | { readonly reason: string };

const HELD = ["typed", "refused", "stopped"] as const;

export function cells(row: string, states: readonly string[] = HELD): Answer[] {
  return states.map((state) => ({ row: `${row} · ${state}` }));
}

export function answers(
  key: string,
  ...found: readonly (Answer | readonly Answer[])[]
): CoverageEntry[] {
  return found.flat().map((answer) => ({ ...answer, key }));
}
