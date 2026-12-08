/** The picker's rows must keep the expected order, with each host row allowed at most once.
 *  Typing a query into a live document can autosave it before search, making the host match too. */
export function doorRowsFault(
  rows: readonly string[],
  expected: readonly string[],
  autosaved: readonly string[]
): string | undefined {
  const taken = new Set<string>();
  let next = 0;
  let fault: string | undefined;
  for (let index = 0; index < rows.length; index++) {
    const row = rows[index];
    if (next < expected.length && row === expected[next]) {
      next++;
    } else if (autosaved.includes(row)) {
      if (taken.has(row)) {
        fault = `autosaved row ${JSON.stringify(row)} is listed twice`;
        break;
      }
      taken.add(row);
    } else {
      if (!expected.includes(row)) {
        fault = `row ${JSON.stringify(row)} is neither expected nor autosaved`;
      } else if (next < expected.length && !rows.includes(expected[next], index)) {
        fault = `expected row ${JSON.stringify(expected[next])} is missing`;
      } else {
        fault = `expected row ${JSON.stringify(row)} is out of order`;
      }
      break;
    }
  }
  if (fault === undefined && next < expected.length) {
    fault = `expected row ${JSON.stringify(expected[next])} is missing`;
  }
  return fault === undefined ? undefined : `Picker rows ${JSON.stringify(rows)}: ${fault}.`;
}
