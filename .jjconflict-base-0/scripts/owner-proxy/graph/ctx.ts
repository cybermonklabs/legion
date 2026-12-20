import { captureCommand } from "./commands.ts";

export interface CtxResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
}

export type RunCtx = (
  args: readonly string[],
  options: { timeoutMs: number; session?: string; stdin?: string }
) => Promise<CtxResult>;

/** The limit of one ctx read; the server can hold a reader behind a long write. */
export const CTX_READ_TIMEOUT_MS = 60_000;

/**
 * Runs `bin` with `CTX_SERVER=server`, and `CTX_SESSION=session` when given, so a write names
 * the judgement that made it in its commit. A run past its limit is killed and answers at once:
 * a process it started can still hold the output pipes open.
 */
export function spawnCtx(server: string, bin = "ctx"): RunCtx {
  return async (args, options) => {
    const env: Record<string, string | undefined> = { ...process.env, CTX_SERVER: server };
    if (options.session === undefined) delete env.CTX_SESSION;
    else env.CTX_SESSION = options.session;
    return captureCommand([bin, ...args], { ...options, env });
  };
}
