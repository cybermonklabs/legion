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

/** Every candidate is present once, with each autosaved row allowed at most once, in any order. */
export function unorderedDoorRowsFault(
  rows: readonly string[],
  expected: readonly string[],
  autosaved: readonly string[]
): string | undefined {
  const unique = new Set(rows);
  if (
    unique.size === rows.length &&
    expected.every((row) => unique.has(row)) &&
    rows.every((row) => expected.includes(row) || autosaved.includes(row))
  ) {
    return undefined;
  }
  return `Picker rows ${JSON.stringify(rows)}: expected candidates ${JSON.stringify(expected)} once each and autosaved rows ${JSON.stringify(autosaved)} at most once each, in any order.`;
}
