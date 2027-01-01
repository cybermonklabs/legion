import { type BrokerEnvironment, usesTokenFile } from "@legion/cipher-client/environment";
import { isOfTradeAfter, lastTradeBegun } from "@legion/cipher-client/token-client";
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
  type NatsServers,
  natsConnectionOptions,
  natsDialFailure,
  natsServersForLog,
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
  untilReplaced,
} from "../nats-credential";
import { type NativeClock, systemClock } from "./clock";
import type { SignedIn } from "./mail-connection";

export interface BrokerSignInOptions {
  readonly env: BrokerEnvironment;
  readonly session: BrokerSessionName;
  readonly tokens?: NatsTokenFunctions;
  readonly servers: NatsServers;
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
  const { env, session, connectionName, dial = connect } = options;
  const { urls: servers, setting } = options.servers;
  const shared = options.tokens ?? sharedTokenFunctions(env, session);
  const warn = (text: string) => {
    try {
      options.warn(text);
    } catch {
      return;
    }
  };
  const { clock = systemClock } = options;
  const open = async (
    broker: SessionNatsCredential,
    signal: AbortSignal | undefined,
    isReplaced: () => boolean = () => false
  ) => {
    await broker.ready({ waitForReady: true, ...(signal === undefined ? {} : { life: signal }) });
    const credential = { kind: "broker", broker } as const;
    try {
      return await connectNats(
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
        {
          credential,
          clock: dialClock(clock),
          stopped: () => signal?.aborted === true || isReplaced(),
        }
      );
    } catch (error) {
      throw new LoggableError(natsDialFailure(natsServersForLog(setting, servers.length), error));
    }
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
      const own = tokensOfOneRights(shared, sessionName(session), clock, (token) => {
        if (!isOpen && hasDropped) return;
        if (!isOpen) hasDropped = true;
        shared.drop(token);
      });
      const credential = brokerNatsCredential(env, session, undefined, undefined, own.tokens);
      const current = () => own.areStill(shared.held(sessionName(session)));
      const isReplaced = () => shared.tradeBeforeRedial === true && !current();
      let connection: NatsConnection;
      try {
        connection = await open(credential, signal, isReplaced);
      } catch (error) {
        if (signal?.aborted !== true && isReplaced()) continue;
        throw error;
      }
      isOpen = true;
      hasDropped = false;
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
  clock: NativeClock,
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
  const tradeAnew = async (signal: AbortSignal): Promise<boolean> => {
    const called = lastTradeBegun();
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
    let token = await trade(signal, true);
    if (!isOfTradeAfter(token.token, called)) {
      shared.drop(token);
      token = await trade(signal, true);
    }
    signal.throwIfAborted();
    return areStill(token);
  };
  return {
    tokens: {
      tradeBeforeRedial: shared.tradeBeforeRedial,
      stood: (token) => shared.stood?.(token),
      refused: (token) => shared.refused?.(token),
      trade: async (signal, waitForReady) => {
        const token = await trade(signal, waitForReady);
        if (!areStill(token)) {
          const tell = onOthers;
          onOthers = undefined;
          tell?.();
          return untilReplaced(
            signal,
            "the session has other rights now, and no connection under them yet"
          );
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
      const expired = Promise.withResolvers<never>();
      const life = new AbortController();
      const cancel = clock.setTimer(TRADE_DEADLINE_MS, () => {
        life.abort();
        expired.reject(new LoggableError(`no new token came within ${TRADE_DEADLINE_MS} ms`));
      });
      try {
        return await Promise.race([
          tradeAnew(AbortSignal.any([signal, life.signal])),
          expired.promise,
        ]);
      } finally {
        cancel();
      }
    },
    onOthers: (tell) => {
      onOthers = tell;
    },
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
