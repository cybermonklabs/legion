export const DISPATCH_WARNING_PREFIX = "dispatch: warning: ";

// `dispatch api` writes the status of an answer it could not use after this prefix, on standard
// error, as one line of digits. A refusal's code word cannot always name it: the server answers
// FILE_STORE_UNAVAILABLE with 502 and with 503, and DOC_SCHEMA with 409 on a stored document
// outside its schema and 500 on an internal failure. A reader that must decide whether to ask
// again reads the number here; standard output keeps the refusal's own words, unchanged.
export const DISPATCH_STATUS_PREFIX = "dispatch: status: ";

export function formatDispatchWarning(warning: string): string {
  return `${DISPATCH_WARNING_PREFIX}${warning.replace(
    /\r\n|[\n\r\u2028\u2029]/g,
    `$&${DISPATCH_WARNING_PREFIX}`
  )}`;
}
