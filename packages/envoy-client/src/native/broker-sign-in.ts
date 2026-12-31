import { type BrokerEnvironment, usesTokenFile } from "@legion/cipher-client/environment";
import {
  type CanonicalScope,
  decodeRoleRequestAuthority,
  encodeRoleRequestAuthority,
} from "@legion/contracts/envoy-native";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { type BrokerSessionName, sessionName } from "../broker-credential";
import { LoggableError } from "../errors";
import {
  connectNats,
  NATS_DIAL_PLAN,
  type NatsDialClock,
  natsConnectionOptions,
} from "../nats-connection";
import {
  brokerNatsCredential,
  keepNatsCredential,
  type NatsToken,
  type NatsTokenFunctions,
  type SessionNatsCredential,
  sessionNatsCredential,
  sharedTokenFunctions,
  TRADE_DEADLINE_MS,
} from "../nats-credential";
import { type NativeClock, systemClock } from "./clock";
import type { SignedIn } from "./mail-connection";

export interface BrokerSignInOptions {
  readonly env: BrokerEnvironment;
  readonly session: BrokerSessionName;
  /** Those of the package's shared broker client unless the host has a client of its own. */
  readonly tokens?: NatsTokenFunctions;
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
  const { env, session, servers, connectionName, dial = connect } = options;
  const shared = options.tokens ?? sharedTokenFunctions(env, session);
  const warn = (text: string) => {
    try {
      options.warn(text);
    } catch {
      return;
    }
  };
  const clock = dialClock(options.clock ?? systemClock);
  const open = async (broker: SessionNatsCredential, signal: AbortSignal | undefined) => {
    await broker.ready({ waitForReady: true, ...(signal === undefined ? {} : { life: signal }) });
    const credential = { kind: "broker", broker } as const;
    return connectNats(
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
      natsConnectionOptions({ servers, name: connectionName, credential }),
      { ...NATS_DIAL_PLAN, budgetMs: TRADE_DEADLINE_MS },
      { credential, clock, stopped: () => signal?.aborted === true }
    );
  };
  let hasDropped = false;
  return async (signal) => {
    if (usesTokenFile(env)) {
      const connection = await open(sessionNatsCredential(env, session), signal);
      return { connection, rights: undefined, current: () => true };
    }
    for (;;) {
      signal?.throwIfAborted();
      let isOpen = false;
      const own = tokensOfOneRights(shared, sessionName(session), (token) => {
        if (!isOpen && hasDropped) return;
        if (!isOpen) hasDropped = true;
        shared.drop(token);
      });
      const credential = brokerNatsCredential(env, session, undefined, undefined, own.tokens);
      const connection = await open(credential, signal);
      isOpen = true;
      hasDropped = false;
      const current = () => own.areStill(shared.held(sessionName(session)));
      let isTaken = false;
      try {
        isTaken = current();
      } finally {
        if (!isTaken) await connection.close();
      }
      if (!isTaken) continue;
      return {
        connection,
        rights: own.rights(),
        pathChange: own.pathChange,
        current,
        refresh: own.refresh,
        follow: (changed) => {
          own.onOthers(changed);
          return keepNatsCredential(connection, credential, warn);
        },
      };
    }
  };
}

function tokensOfOneRights(
  shared: NatsTokenFunctions,
  session: string,
  drop: NatsTokenFunctions["drop"]
): {
  readonly tokens: NatsTokenFunctions;
  readonly rights: () => CanonicalScope | undefined;
  readonly pathChange: () => bigint | undefined;
  readonly areStill: (token: NatsToken | undefined) => boolean;
  readonly onOthers: (tell: () => void) => void;
  readonly refresh: (signal: AbortSignal) => Promise<boolean>;
} {
  let first: { readonly rights: Rights | undefined } | undefined;
  let onOthers: (() => void) | undefined;
  let pending: Promise<NatsToken> | undefined;
  let newest: NatsToken | undefined;
  const trade = async (signal?: AbortSignal, waitForReady?: boolean): Promise<NatsToken> => {
    const request = shared.trade(signal, waitForReady);
    pending = request;
    try {
      newest = await request;
      return newest;
    } finally {
      if (pending === request) pending = undefined;
    }
  };
  const areStill = (token: NatsToken | undefined) =>
    token === undefined || first === undefined || rightsOf(token)?.text === first.rights?.text;
  return {
    tokens: {
      trade: async (signal, waitForReady) => {
        const token = await trade(signal, waitForReady);
        if (!areStill(token)) {
          const tell = onOthers;
          onOthers = undefined;
          tell?.();
          return untilReplaced(signal);
        }
        first ??= { rights: rightsOf(token) };
        return token;
      },
      held: (name) => {
        const token = shared.held(name);
        return areStill(token) ? token : undefined;
      },
      drop,
    },
    rights: () => first?.rights?.scope,
    pathChange: () => {
      const place = (shared.held(session) ?? newest)?.token.pathPlace ?? undefined;
      return place === undefined ? undefined : BigInt(place);
    },
    areStill,
    refresh: async (signal) => {
      if (pending !== undefined) {
        try {
          await pending;
        } catch {
          signal.throwIfAborted();
        }
      }
      signal.throwIfAborted();
      const held = shared.held(session);
      if (held !== undefined) shared.drop(held);
      const token = await trade(signal, true);
      signal.throwIfAborted();
      return areStill(token);
    },
    onOthers: (tell) => {
      onOthers = tell;
    },
  };
}

function untilReplaced(signal: AbortSignal | undefined): Promise<never> {
  const { promise, reject } = Promise.withResolvers<never>();
  const end = () =>
    reject(new LoggableError("the session has other rights now, and no connection under them yet"));
  if (signal === undefined || signal.aborted) end();
  else signal.addEventListener("abort", end, { once: true });
  return promise;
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
