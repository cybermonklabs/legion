/**
 * How `bun run ui` (`ui.ts`) knows that the fake answering a port is the one it started: it hands
 * the fake a token for the launch, and the fake's report carries it back. Another program on the
 * port, or an earlier fake, cannot answer with it. Each attempt reads the whole answer within a
 * time limit, so a program that accepts the connection and never finishes its body is a no, not
 * a hang.
 */

/** The environment variable that hands the fake its launch token. */
export const FAKE_TOKEN_ENV = "DISPATCH_FAKE_TOKEN";
/** The response header of `GET /__fake/report` that carries the token back. */
export const FAKE_TOKEN_HEADER = "x-dispatch-fake-token";

/** Whether `url` answers 200 with `token` in the token header, and its whole body, within
 *  `attemptMs`. */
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

/** Tries `answersWithToken` every 100 ms until it holds or `withinMs` passes. */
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
