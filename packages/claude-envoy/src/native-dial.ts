import { signInOnDemand } from "@legion/envoy-client/host/native-build"
import { systemClock } from "@legion/envoy-client/native/clock"
import { brokerNatsCredential } from "@legion/envoy-client/nats-credential"
import { connect } from "@nats-io/transport-node"
import { type ChannelNatsSettings, channelReopener, dialChannelNats } from "./channel-connection"
import type { NativeSessionOptions } from "./native-channel"

export interface NativeDialOptions extends Pick<NativeSessionOptions, "useStream"> {
  readonly name: string
  readonly listenerUrl: string
  readonly signal: AbortSignal
  readonly stopping: () => boolean
  readonly warn: (text: string) => void
}

export function nativeDial(
  options: NativeDialOptions,
): Pick<NativeSessionOptions, "clock" | "dialRelay" | "signIn" | "useStream"> {
  const { listenerUrl, name, stopping, useStream, warn } = options
  return {
    clock: systemClock,
    useStream,
    signIn: (served, tokens, servers) =>
      signInOnDemand({
        env: process.env,
        session: () => served,
        ...(tokens === undefined ? {} : { tokens }),
        servers,
        connectionName: name,
        warn,
        dial: connect,
      }),
    async dialRelay(served, { servers, signal: life, tokens }) {
      const signal = AbortSignal.any([options.signal, life])
      const dialledFor: ChannelNatsSettings = {
        natsUrls: servers.urls,
        natsServersSetting: servers.setting,
        natsCredential: {
          kind: "broker",
          broker: brokerNatsCredential(process.env, served, undefined, undefined, tokens),
        },
      }
      const relay = await dialChannelNats(dialledFor, () => served, name, warn, connect, signal)
      let stop = relay.stop
      return {
        connection: relay.connection,
        stop: () => stop(),
        reopen: channelReopener({
          inbound: dialledFor,
          listenerUrl,
          session: () => served,
          name,
          signal,
          stopping,
          warn,
          swapKeeper: (next) => {
            stop()
            stop = next
          },
          admitting: () => undefined,
          useConnection: useStream,
        }),
      }
    },
  }
}
