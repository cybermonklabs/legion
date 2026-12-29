import type { CanonicalScope } from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";

/** A connection and the token rights under which it was opened. */
export interface SignedIn {
  readonly connection: NatsConnection;
  readonly rights: CanonicalScope | undefined;
  readonly pathChange?: bigint;
  /** Renews the connection's token and reports different rights. */
  readonly follow?: (changed: () => void) => () => void;
  readonly current: () => boolean;
  /** Requests a new token. True retains the connection, false requires its replacement. */
  readonly refresh?: (signal: AbortSignal) => Promise<boolean>;
}
