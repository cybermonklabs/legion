import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import { connect } from "@nats-io/transport-node"
import { type ChannelNatsSettings, dialChannelNats } from "./channel-connection"
import type { ChannelConnection } from "./channel-topics"

const VIEW_REOPEN_MS = 5_000

export async function keepViewConnection(options: {
  readonly view: ChannelNatsSettings
  readonly name: string
  readonly signal: AbortSignal
  readonly warn: (text: string) => void
  readonly swapKeeper: (stop: () => void) => void
  readonly use: (connection: ChannelConnection) => void
}): Promise<void> {
  const { signal, warn } = options
  while (!signal.aborted) {
    const { connection, stop } = await dialChannelNats(
      options.view,
      options.name,
      (text) => warn(text),
      connect,
      signal,
    )
    const closed = connection.closed()
    options.swapKeeper(stop)
    options.use(connection)
    const why = await closed
    stop()
    if (signal.aborted) return
    warn(
      `the live view's connection to NATS closed${why instanceof Error ? ` (${messageFor(why)})` : ""}; it opens again in ${VIEW_REOPEN_MS} ms`,
    )
    await delay(VIEW_REOPEN_MS, undefined, { signal })
  }
}
