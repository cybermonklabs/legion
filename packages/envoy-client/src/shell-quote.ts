/** Quotes `value` as one POSIX shell word, bare only when nonempty and every character is in
 *  [A-Za-z0-9_@%+=:,./-]; otherwise single-quoted, with each ' written as '\''.
 *  The bare-word policy matches Python's shlex.quote. Shared cases in
 *  packages/envoy/scripts/fixtures/shell-quote.json also cover dev-postgres.sh's `quote` and
 *  Go's internal/shellquote, which uses shlex.quote's different apostrophe spelling. */
export function shellQuote(value: string): string {
  return /^[A-Za-z0-9_@%+=:,./-]+$/.test(value) ? value : `'${value.replaceAll("'", "'\\''")}'`;
}
