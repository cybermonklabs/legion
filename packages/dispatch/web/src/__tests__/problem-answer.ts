interface Refusal {
  readonly code: string;
  readonly error: string;
  readonly hint?: string;
  readonly cause?: string | null;
}

export function problemAnswer(status: number, title: string, refusal: Refusal): Response {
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
