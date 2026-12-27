import type { NatsConnection } from "@nats-io/nats-core";

/** The most that a caller of `reconnectAfterFlush` with no less time lets it wait. */
export const RECONNECT_FLUSH_MS = 5_000;

const FLUSHES = 3;

/**
 * Reconnects `connection` once the server has taken what it published, or after `boundMs`:
 * nats.js destroys the socket of a forced reconnect with all that still waits in it. A further
 * flush covers what was published during the one before, up to three in all, so a stream that
 * never pauses does not hold the reconnect back. A connection that is down is not waited for, and
 * none is reconnected that came back by itself in the meantime (`wanted`).
 */
export async function reconnectAfterFlush(
  connection: Pick<NatsConnection, "flush" | "reconnect" | "stats">,
  boundMs: number,
  wanted: () => boolean
): Promise<void> {
  const late = Promise.withResolvers<false>();
  const timer = setTimeout(() => late.resolve(false), boundMs);
  try {
    for (let flush = 0; flush < FLUSHES && !isDown(connection); flush++) {
      const published = connection.stats().outMsgs;
      const flushed = await Promise.race([
        connection.flush().then(
          () => true,
          () => false
        ),
        late.promise,
      ]);
      if (!flushed || connection.stats().outMsgs === published) break;
    }
  } finally {
    clearTimeout(timer);
  }
  if (wanted()) await connection.reconnect();
}

function isDown(connection: object): boolean {
  const { protocol } = connection as { readonly protocol?: { readonly connected?: boolean } };
  return protocol?.connected === false;
}
