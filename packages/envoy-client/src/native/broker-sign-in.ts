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
    for (;;) {
      const presented = presenting(broker);
      const credential = { kind: "broker", broker: presented.credential } as const;
      const connection = await connectNats(
        dial,
        natsConnectionOptions({ servers, name: connectionName, credential }),
        NATS_DIAL_PLAN,
        { credential, clock }
      );
      const rights = presented.dialled();
      if (rightsOf(broker)?.text === rights?.text) {
        return {
          connection,
          rights: rights?.scope,
          follow: (changed) =>
            keepNatsCredential(connection, watched(broker, rights, presented.on(changed)), warn),
        };
      }
      connection
        .close()
        .catch((error: unknown) => warn(`a connection did not close: ${String(error)}`));
    }
  };
}

/** `broker` for one connection, whose rights are those of the token that opened it. The connection
 * presents the newest token each time it comes back, and that one can have other rights. */
function presenting(broker: SessionNatsCredential) {
  let rights = rightsOf(broker);
  let isOpen = false;
  let tell = () => {};
  const credential: SessionNatsCredential = broker.file
    ? broker
    : {
        ...broker,
        authenticator: (nonce) => {
          const auth = broker.authenticator(nonce);
          if (auth === undefined) return auth;
          const now = rightsOf(broker);
          if (!isOpen) rights = now;
          else if (now?.text !== rights?.text) tell();
          return auth;
        },
      };
  return {
    credential,
    dialled: () => {
      isOpen = true;
      return rights;
    },
    on: (changed: () => void) => {
      let isTold = false;
      tell = () => {
        if (!isTold) changed();
        isTold = true;
      };
      return tell;
    },
  };
}

function dialClock(clock: NativeClock): NatsDialClock {
  return {
    now: () => clock.now(),
    sleep: (ms) => new Promise((resolve) => clock.setTimer(ms, resolve)),
    arm: (ms, expire) => clock.setTimer(ms, expire),
  };
}

interface Rights {
  readonly scope: CanonicalScope;
  readonly text: string;
}

function rightsOf(broker: SessionNatsCredential): Rights | undefined {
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
  rights: Rights | undefined,
  changed: () => void
): SessionNatsCredential {
  if (broker.file) return broker;
  const isOther = () => rightsOf(broker)?.text !== rights?.text;
  return {
    ...broker,
    needsReconnect: () => !isOther() && broker.needsReconnect(),
    renew: async (signal, waitForReady) => {
      await broker.renew(signal, waitForReady);
      if (isOther()) changed();
    },
  };
}
