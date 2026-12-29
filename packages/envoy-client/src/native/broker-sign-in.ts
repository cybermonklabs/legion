import {
  type CanonicalScope,
  decodeRoleRequestAuthority,
  encodeRoleRequestAuthority,
} from "@legion/contracts/envoy-native";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  connectNats,
  NATS_DIAL_PLAN,
  type NatsDialClock,
  natsConnectionOptions,
} from "../nats-connection";
import {
  keepNatsCredential,
  type NatsToken,
  noAuthService,
  type SessionNatsCredential,
  TRADE_DEADLINE_MS,
} from "../nats-credential";
import { type NativeClock, systemClock } from "./clock";
import type { SignedIn } from "./role-links";

export interface BrokerSignInOptions {
  readonly credential: () => SessionNatsCredential;
  readonly token: () => NatsToken | undefined;
  readonly servers: readonly string[];
  readonly connectionName: string;
  readonly warn: (text: string) => void;
  readonly dial?: (options: ConnectionOptions) => Promise<NatsConnection>;
  readonly clock?: NativeClock;
}

interface Rights {
  readonly scope: CanonicalScope;
  readonly text: string;
}

export function brokerSignIn(
  options: BrokerSignInOptions
): (signal?: AbortSignal) => Promise<SignedIn> {
  const { servers, connectionName, dial = connect } = options;
  const warn = (text: string) => {
    try {
      options.warn(text);
    } catch {
      return;
    }
  };
  const clock = dialClock(options.clock ?? systemClock);
  return async (signal) => {
    const broker = options.credential();
    await broker.ready({ waitForReady: true, ...(signal === undefined ? {} : { life: signal }) });
    for (;;) {
      signal?.throwIfAborted();
      let snapshot = broker.file ? undefined : options.token();
      const rights = rightsOf(snapshot);
      let presented: string | undefined;
      let tell = () => {};
      const current = () => broker.file || options.token()?.token.accessToken === presented;
      const sameRights = () => rightsOf(options.token())?.text === rights?.text;
      const credential: SessionNatsCredential = broker.file
        ? broker
        : {
            ...broker,
            authenticator: (nonce) => {
              if (nonce === undefined || nonce === "") throw new Error(noAuthService("role mail"));
              if (snapshot === undefined) return undefined;
              presented = snapshot.token.accessToken;
              if (options.token()?.token.accessToken === presented) {
                const auth = broker.authenticator(nonce);
                if (auth !== undefined && "auth_token" in auth && auth.auth_token === presented)
                  return auth;
              }
              const accessToken = snapshot.token.accessToken;
              const proof = snapshot.key.connectionProof({ accessToken, nonce });
              return {
                auth_token: accessToken,
                sig: Buffer.from(proof, "utf8").toString("base64url"),
              };
            },
            needsReconnect: () => sameRights() && snapshot?.token.accessToken !== presented,
            refused: (error) => (current() ? broker.refused(error) : undefined),
            renew: async (signal, waitForReady) => {
              await broker.renew(signal, waitForReady);
              if (!sameRights()) tell();
              else snapshot = options.token();
            },
          };
      const stated = { kind: "broker", broker: credential } as const;
      const connection = await connectNats(
        (opened) => {
          const dialOptions = opened as ConnectionOptions & { abandonSignal?: AbortSignal };
          if (signal !== undefined) {
            dialOptions.abandonSignal = AbortSignal.any([
              signal,
              ...(dialOptions.abandonSignal === undefined ? [] : [dialOptions.abandonSignal]),
            ]);
          }
          return dial(dialOptions);
        },
        natsConnectionOptions({ servers, name: connectionName, credential: stated }),
        { ...NATS_DIAL_PLAN, budgetMs: TRADE_DEADLINE_MS },
        { credential: stated, clock, stopped: () => signal?.aborted === true }
      );
      if (current())
        return {
          connection,
          rights: rights?.scope,
          current,
          ...(!broker.file && {
            follow: (changed) => {
              let told = false;
              tell = () => {
                if (told) return;
                told = true;
                changed();
              };
              if (!sameRights()) queueMicrotask(tell);
              return keepNatsCredential(connection, credential, warn);
            },
          }),
        };
      await connection.close();
    }
  };
}

function dialClock(clock: NativeClock): NatsDialClock {
  return {
    now: () => clock.now(),
    sleep: (ms) => {
      const { promise, resolve } = Promise.withResolvers<void>();
      clock.setTimer(ms, resolve);
      return promise;
    },
    arm: (ms, expire) => clock.setTimer(ms, expire),
  };
}

function rightsOf(snapshot: NatsToken | undefined): Rights | undefined {
  if (snapshot?.token.authority == null) return undefined;
  try {
    const authority = decodeRoleRequestAuthority(
      JSON.stringify({ scope: snapshot.token.authority })
    );
    if (!("scope" in authority)) return undefined;
    return { scope: authority.scope, text: encodeRoleRequestAuthority(authority) };
  } catch {
    return undefined;
  }
}
