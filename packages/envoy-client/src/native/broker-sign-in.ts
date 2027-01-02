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
  NatsListHeldError,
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
import { logNatsOutages } from "../nats-outage";
import { type NativeClock, systemClock } from "./clock";
import type { PathNeed, SignedIn } from "./mail-connection";
import { type OtherPath, OtherPathError, otherPathOf } from "./mail-path";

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

const OWN_SENDS = "own";

export function brokerSignIn(
  options: BrokerSignInOptions
): (signal?: AbortSignal, need?: PathNeed) => Promise<SignedIn> {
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
  const watched = (connection: NatsConnection): NatsConnection => {
    logNatsOutages(connection, {
      session: () => sessionName(session),
      log: warn,
      clock: dialClock(clock),
    });
    return connection;
  };
  const open = async (
    broker: SessionNatsCredential,
    signal: AbortSignal | undefined,
    isOver: () => boolean = () => false
  ) => {
    await broker.ready({ waitForReady: true, ...(signal === undefined ? {} : { life: signal }) });
    let isListHeld = false;
    const refused: SessionNatsCredential["refused"] = (error) => {
      const refusal = broker.refused(error);
      isListHeld ||= refusal?.listDiffers !== undefined;
      return refusal;
    };
    const credential = { kind: "broker", broker: { ...broker, refused } } as const;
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
          stopped: () => signal?.aborted === true || isOver() || isListHeld,
        }
      );
    } catch (error) {
      if (error instanceof NatsListHeldError) throw error;
      throw new LoggableError(natsDialFailure(natsServersForLog(setting, servers.length), error));
    }
  };
  let hasDropped = false;
  return async (signal, need) => {
    if (usesTokenFile(env)) {
      const connection = await open(sessionNatsCredential(env, session), signal);
      return { connection: watched(connection), rights: undefined, current: () => true };
    }
    for (;;) {
      signal?.throwIfAborted();
      let isOpen = false;
      const own = tokensOfOneRights(shared, sessionName(session), clock, need, (token) => {
        if (!isOpen && hasDropped) return;
        if (!isOpen) hasDropped = true;
        shared.drop(token);
      });
      const credential = brokerNatsCredential(env, session, undefined, undefined, own.tokens);
      const current = () => own.areStill(shared.held(sessionName(session)));
      const isReplaced = () => shared.tradeBeforeRedial === true && !current();
      const otherPath = () => (need === undefined ? undefined : own.otherPath());
      let connection: NatsConnection;
      try {
        connection = await open(
          credential,
          signal,
          () => isReplaced() || otherPath() !== undefined
        );
      } catch (error) {
        const path = otherPath();
        if (signal?.aborted !== true && path !== undefined) throw new OtherPathError(path);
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
        connection: watched(connection),
        rights: own.rights(),
        ownSends: own.ownSends,
        pathChange: own.pathChange,
        otherPath: own.otherPath,
        current,
        refresh: own.refresh,
        follow: (changed, otherPath) => {
          own.onOthers(changed);
          if (otherPath !== undefined) own.onOtherPath(otherPath);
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
  need: PathNeed | undefined,
  drop: NatsTokenFunctions["drop"]
): {
  readonly tokens: NatsTokenFunctions;
  readonly rights: () => CanonicalScope | undefined;
  readonly ownSends: () => boolean;
  readonly pathChange: () => bigint | undefined;
  readonly otherPath: () => OtherPath | undefined;
  readonly areStill: (token: NatsToken | undefined) => boolean;
  readonly onOthers: (tell: () => void) => void;
  readonly onOtherPath: (tell: () => void) => void;
  readonly refresh: (signal: AbortSignal) => Promise<boolean>;
} {
  let first: { readonly rights: Rights | undefined } | undefined;
  let onOthers: (() => void) | undefined;
  let onOtherPath = () => {};
  let pending: Promise<NatsToken> | undefined;
  let newest: NatsToken | undefined;
  const pathBeside = (token: NatsToken | undefined) =>
    token === undefined || need === undefined ? undefined : otherPathOf(token.token);
  const present = () => shared.held(session) ?? newest;
  const hasFirstRights = (token: NatsToken) =>
    first === undefined || rightsOf(token)?.text === first.rights?.text;
  const tellOthers = () => {
    const tell = onOthers;
    onOthers = undefined;
    tell?.();
  };
  const trade = async (signal?: AbortSignal, waitForReady?: boolean): Promise<NatsToken> => {
    const request = shared.trade(signal, waitForReady);
    pending = request;
    try {
      newest = await request;
    } finally {
      if (pending === request) pending = undefined;
    }
    const other = pathBeside(newest);
    if (other === undefined) return newest;
    if (other.kind === "unknown") shared.drop(newest);
    if (!hasFirstRights(newest)) tellOthers();
    onOtherPath();
    throw new OtherPathError(other);
  };
  const areStill = (token: NatsToken | undefined) =>
    token === undefined || pathBeside(token) !== undefined || hasFirstRights(token);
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
          tellOthers();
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
        return pathBeside(token) === undefined && areStill(token) ? token : undefined;
      },
      drop,
    },
    rights: () => first?.rights?.scope,
    ownSends: () => present()?.token.sends === OWN_SENDS,
    pathChange: () => {
      const place = present()?.token.pathPlace ?? undefined;
      return place === undefined ? undefined : BigInt(place);
    },
    otherPath: () => {
      const token = present();
      return token && otherPathOf(token.token);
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
    onOtherPath: (tell) => {
      onOtherPath = tell;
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
