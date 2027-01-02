import { signInOnDemand } from "@legion/envoy-client/host/native-build"
import { systemClock } from "@legion/envoy-client/native/clock"
import { connect } from "@nats-io/transport-node"
import type { NativeSessionOptions } from "./native-channel"

export interface NativeDialOptions extends Pick<NativeSessionOptions, "useStream"> {
  readonly name: string
  readonly warn: (text: string) => void
}

export function nativeDial({
  name,
  useStream,
  warn,
}: NativeDialOptions): Pick<NativeSessionOptions, "clock" | "signIn" | "useStream"> {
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
  }
}
