/** The expected prefix is exact; the autosaved tail is either absent or complete and ordered. */
export function doorRowsFault(
  rows: readonly string[],
  expected: readonly string[],
  autosaved: readonly string[]
): string | undefined {
  if (
    (rows.length === expected.length || rows.length === expected.length + autosaved.length) &&
    expected.every((row, index) => rows[index] === row) &&
    (rows.length === expected.length ||
      autosaved.every((row, index) => rows[expected.length + index] === row))
  ) {
    return undefined;
  }
  return `Picker rows ${JSON.stringify(rows)}: expected prefix ${JSON.stringify(expected)} with no tail or the complete autosaved tail ${JSON.stringify(autosaved)}.`;
}
