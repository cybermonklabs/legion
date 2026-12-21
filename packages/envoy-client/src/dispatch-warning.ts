/** What starts each physical line of a warning, which `cliRefusals` reads as no refusal. */
export const DISPATCH_WARNING_PREFIX = "dispatch: warning: ";

/** Prefixes every physical warning line, preserving separators and path characters.
 * CRLF is one boundary; LF, lone CR, U+2028 and U+2029 are boundaries too. */
export function formatDispatchWarning(warning: string): string {
  return `${DISPATCH_WARNING_PREFIX}${warning.replace(
    /\r\n|[\n\r\u2028\u2029]/g,
    `$&${DISPATCH_WARNING_PREFIX}`
  )}`;
}
