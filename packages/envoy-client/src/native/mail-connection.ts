import type { CanonicalScope } from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";

export interface SignedIn {
  readonly connection: NatsConnection;
  readonly rights: CanonicalScope | undefined;
  readonly pathChange?: () => bigint | undefined;
  readonly follow?: (changed: () => void) => () => void;
  readonly current: () => boolean;
  readonly refresh?: (signal: AbortSignal) => Promise<boolean>;
}
