/** The body of a refusal by `PATCH /api/v2/me/marks`, whose only name for the fault is its code. */
export function markRefusalBody(status: number, title: string, code: string, error: string) {
  return {
    type: `https://cybermonklabs.github.io/legion/dispatch/reference/problems/#${code.toLowerCase()}`,
    title,
    status,
    detail: error,
    code,
    error,
  };
}
