export function problemResponse(
  status: number,
  title: string,
  refusal: { code: string; error: string; hint?: string; received?: number }
): Response {
  const body = {
    type: `https://cybermonklabs.github.io/legion/dispatch/reference/problems/#${refusal.code.toLowerCase()}`,
    title,
    status,
    detail: refusal.error,
    ...refusal,
  };
  return new Response(`${JSON.stringify(body)}\n`, {
    status,
    headers: { "Content-Type": "application/problem+json" },
  });
}
