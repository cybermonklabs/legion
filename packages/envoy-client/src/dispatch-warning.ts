export const DISPATCH_WARNING_PREFIX = "dispatch: warning: ";

export function formatDispatchWarning(warning: string): string {
  return `${DISPATCH_WARNING_PREFIX}${warning.replace(
    /\r\n|[\n\r\u2028\u2029]/g,
    `$&${DISPATCH_WARNING_PREFIX}`
  )}`;
}
