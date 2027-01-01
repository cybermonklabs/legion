/**
 * What `bun run ui` (`ui.ts`) needs to own the processes it starts.
 *
 * Readiness: it hands the fake a token for the launch, and the fake's report carries it back.
 * Another program on the port, or an earlier fake, cannot answer with it. Each attempt reads the
 * whole answer within a time limit, so a program that accepts the connection and never finishes
 * its body is a no, not a hang.
 *
 * Shutdown: `bun run ui` alone ends the command. Vite's own exit handlers are taken off
 * (`withoutExitHandlers`), and the fake ends when its standard input closes (`exitWhenStdinCloses`),
 * which happens when `bun run ui` ends in any way, a SIGKILL included.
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

/** Runs `start`, then takes off every SIGTERM and stdin-end handler it added. Vite adds handlers
 *  that close Vite and exit at once, before the caller can stop what else it started. */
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

/** Exits with `code` when standard input closes: the fake's tie to the `bun run ui` that holds the
 *  other end of the pipe. */
export function exitWhenStdinCloses(code: number): void {
  process.stdin.on("end", () => process.exit(code));
  process.stdin.on("close", () => process.exit(code));
  process.stdin.resume();
}
