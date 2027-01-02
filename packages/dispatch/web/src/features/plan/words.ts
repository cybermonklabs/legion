export function keptByWords<Row>(
  rows: readonly Row[],
  query: string | null | undefined,
  wordsOf: (row: Row) => string,
  keyOf: (row: Row) => string
): ReadonlySet<string> | undefined {
  const wanted = (query ?? "").trim().toLowerCase();
  if (wanted === "") return undefined;
  return new Set(
    rows.flatMap((row) => (wordsOf(row).toLowerCase().includes(wanted) ? [keyOf(row)] : []))
  );
}

export const CHILD_PLANS_UNREADABLE = "Could not load the child plans.";
