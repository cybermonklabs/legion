export const DISPATCH_WARNING_PREFIX = "dispatch: warning: ";
// `dispatch api` writes the HTTP status of an answer it could not use after this prefix, on standard
// error, as one line of digits; a reader that must decide whether to ask again reads it here.
export const DISPATCH_STATUS_PREFIX = "dispatch: status: ";

export function formatDispatchWarning(warning: string): string {
  return `${DISPATCH_WARNING_PREFIX}${warning.replace(
    /\r\n|[\n\r\u2028\u2029]/g,
    `$&${DISPATCH_WARNING_PREFIX}`
  )}`;
}
