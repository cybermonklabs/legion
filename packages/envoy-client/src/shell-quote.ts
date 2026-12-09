/** Quotes `value` as one POSIX shell word, bare only when nonempty and every character is in
 *  [A-Za-z0-9_@%+=:,./-]; otherwise single-quoted, with each ' written as '\''.
 *  The bare-word policy matches Python's shlex.quote. The cases in
 *  packages/envoy/scripts/fixtures/shell-quote.json hold this function
 *  (packages/dispatch/e2e/__tests__/local-instance-support.test.ts) and dev-postgres.sh's `quote`
 *  (packages/envoy/scripts/dev-postgres.test.sh) to the same words. */
export function shellQuote(value: string): string {
  return /^[A-Za-z0-9_@%+=:,./-]+$/.test(value) ? value : `'${value.replaceAll("'", "'\\''")}'`;
}
