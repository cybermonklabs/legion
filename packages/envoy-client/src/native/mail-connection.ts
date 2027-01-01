import type { CanonicalScope } from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import type { OtherPath } from "./mail-path";

export interface SignedIn {
  readonly connection: NatsConnection;
  readonly rights: CanonicalScope | undefined;
  readonly pathChange?: () => bigint | undefined;
  /** What the present token says of the path, where that is not the new one. */
  readonly otherPath?: () => OtherPath | undefined;
  readonly follow?: (changed: () => void, otherPath?: () => void) => () => void;
  readonly current: () => boolean;
  readonly refresh?: (signal: AbortSignal) => Promise<boolean>;
}

/** What a connection is for where that needs the new path. Role mail runs on both paths. */
export type PathNeed = "session-mail";

/** With a need it opens no connection under a token of another path, and rejects with an `OtherPathError`. */
export type SignIn = (signal: AbortSignal, need?: PathNeed) => Promise<SignedIn>;
