import type { CanonicalScope } from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";

/** A connection and the token rights under which it was opened. */
export interface SignedIn {
  readonly connection: NatsConnection;
  readonly rights: CanonicalScope | undefined;
  /** The number of the session's newest move, as the present token names it. A renewed token can name a newer one. */
  readonly pathChange?: () => bigint | undefined;
  /** Renews the connection's token and reports different rights. */
  readonly follow?: (changed: () => void) => () => void;
  readonly current: () => boolean;
  /** Asks for a new token. True keeps the connection, and false means that its rights are others now. */
  readonly refresh?: (signal: AbortSignal) => Promise<boolean>;
}
