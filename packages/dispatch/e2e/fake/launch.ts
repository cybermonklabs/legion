export const FAKE_TOKEN_ENV = "DISPATCH_FAKE_TOKEN";
export const FAKE_TOKEN_HEADER = "x-dispatch-fake-token";

export async function answersWithToken(
  url: string,
  token: string,
  attemptMs: number
): Promise<boolean> {
  try {
    const response = await fetch(url, { signal: AbortSignal.timeout(attemptMs) });
    await response.arrayBuffer();
    return response.status === 200 && response.headers.get(FAKE_TOKEN_HEADER) === token;
  } catch {
    return false;
  }
}

export async function awaitToken(
  url: string,
  token: string,
  limits: { readonly attemptMs: number; readonly withinMs: number }
): Promise<boolean> {
  const deadline = Date.now() + limits.withinMs;
  while (Date.now() < deadline) {
    const left = Math.max(1, deadline - Date.now());
    if (await answersWithToken(url, token, Math.min(limits.attemptMs, left))) return true;
    await Bun.sleep(100);
  }
  return false;
}

export async function withoutExitHandlers<T>(start: () => Promise<T>): Promise<T> {
  const sigterm = new Set(process.listeners("SIGTERM"));
  const stdinEnd = new Set(process.stdin.listeners("end"));
  const started = await start();
  for (const handler of process.listeners("SIGTERM")) {
    if (!sigterm.has(handler)) process.off("SIGTERM", handler);
  }
  for (const handler of process.stdin.listeners("end")) {
    if (!stdinEnd.has(handler)) process.stdin.off("end", handler);
  }
  return started;
}

export function exitWhenStdinCloses(code: number): void {
  process.stdin.on("end", () => process.exit(code));
  process.stdin.on("close", () => process.exit(code));
  process.stdin.resume();
}
