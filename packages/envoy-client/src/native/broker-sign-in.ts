import {
  type CanonicalScope,
  encodeRoleRequestAuthority,
  type TokenAnswer,
} from "@legion/contracts/envoy-native";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  connectNats,
  NATS_DIAL_PLAN,
  type NatsDialClock,
  natsConnectionOptions,
} from "../nats-connection";
import { keepNatsCredential, type SessionNatsCredential } from "../nats-credential";
import { type NativeClock, systemClock } from "./clock";
import type { SignedIn } from "./role-links";

export interface BrokerSignInOptions {
  readonly credential: () => SessionNatsCredential;
  readonly servers: readonly string[];
  readonly connectionName: string;
  readonly warn: (text: string) => void;
  readonly dial?: (options: ConnectionOptions) => Promise<NatsConnection>;
  readonly clock?: NativeClock;
}

export function brokerSignIn(options: BrokerSignInOptions): () => Promise<SignedIn> {
  const { servers, connectionName, warn, dial = connect } = options;
  const clock = dialClock(options.clock ?? systemClock);
  return async () => {
    const broker = options.credential();
    await broker.ready({ waitForReady: true });
    const credential = { kind: "broker", broker } as const;
    const connection = await connectNats(
      dial,
      natsConnectionOptions({ servers, name: connectionName, credential }),
      NATS_DIAL_PLAN,
      { credential, clock }
    );
    const rights = rightsOf(broker);
    return {
      connection,
      rights: rights?.scope,
      follow: (changed) =>
        keepNatsCredential(connection, watched(broker, rights?.text, changed), warn),
    };
  };
}

function dialClock(clock: NativeClock): NatsDialClock {
  return {
    now: () => clock.now(),
    sleep: (ms) => new Promise((resolve) => clock.setTimer(ms, resolve)),
    arm: (ms, expire) => clock.setTimer(ms, expire),
  };
}

function rightsOf(
  broker: SessionNatsCredential
): { readonly scope: CanonicalScope; readonly text: string } | undefined {
  const authority: TokenAnswer | undefined = broker.file ? undefined : broker.authority?.();
  if (authority === undefined) return undefined;
  const scope = authority as CanonicalScope;
  try {
    return { scope, text: encodeRoleRequestAuthority({ scope }) };
  } catch {
    return undefined;
  }
}

function watched(
  broker: SessionNatsCredential,
  text: string | undefined,
  changed: () => void
): SessionNatsCredential {
  if (broker.file) return broker;
  const isOther = () => rightsOf(broker)?.text !== text;
  return {
    ...broker,
    needsReconnect: () => !isOther() && broker.needsReconnect(),
    renew: async (signal, waitForReady) => {
      await broker.renew(signal, waitForReady);
      if (isOther()) changed();
    },
  };
}
