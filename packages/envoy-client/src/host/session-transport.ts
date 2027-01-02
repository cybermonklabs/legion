import type { DeliveryCapability } from "@legion/contracts";
import type { EnvoyPresence, RoleReleaseMode } from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import type { PathServers } from "../envoy-settings";
import { LoggableError, messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import type { RoleName } from "../native/host";
import type { RoleMail } from "../native/mail-open";
import type { RoleHolder } from "../native/mail-options";
import type { TopicChange } from "../native/session-news";
import type { NatsServers } from "../nats-connection";
import { type NatsTokenFunctions, rightsOf } from "../nats-credential";
import type { HandledIdentity } from "./identity";
import type { NativeRemovalHost } from "./native-removals";
import { type OnPath, savesPathAnswers } from "./path-loss";
import type { RecordView } from "./records";
import {
  type NativeSessionPayload,
  type Notice,
  type ReplacedSession,
  replacedChain,
} from "./records-native";
import { openSavedCards, type SavedCards } from "./saved-cards";
import type {
  Ended,
  OpenSessionMail,
  SessionMail,
  SessionMailOpening,
  TakeOrder,
} from "./session-mail";
import {
  type HandledBefore,
  lineIdentityIn,
  type OpenSessionMail as MailHost,
  openSessionMailHost,
  type SessionMailHarness,
  type SessionMailHostSetup,
  type StoppedMessage,
  type Unfinished,
  unsavedLines,
} from "./session-mail-host";
import { movingWords } from "./session-mail-words";
import {
  createSessionOutage,
  openRefusalIds,
  owedEndIds,
  roleKey,
  type ToldSilences,
} from "./session-outage";
import {
  canGoNative,
  createTransportPath,
  type DeliveryModes,
  type NativePathCapabilities,
  REPLACES_MAX,
  type TokenPathRequest,
  type TransportBroker,
  type TransportConnection,
  type TransportFactoryInput,
  type TransportPath,
  type TransportPathController,
  type TransportPathStatus,
  tokenPathRequest,
} from "./transport-path";

export type { HostWord, RoleName } from "../native/host";
export type { TopicChange } from "../native/session-news";
export type { NativeRemovalHost } from "./native-removals";
export type { SessionMail, SessionMailOpening, SessionNews, TakeOrder } from "./session-mail";
export type { TokenPathRequest } from "./transport-path";

const END_WITHIN_MS = 5_000;
const CLAIM_WITHIN_MS = 5_000;
const MOVE_WITHIN_MS = 10_000;

type SignIn = SessionMailOpening["signIn"];
type Start = TransportFactoryInput<undefined>;

export type RelayStart = Omit<Start, "context">;

export interface NativePath {
  readonly openSessionMail: OpenSessionMail;
  readonly broker: (request: TokenPathRequest, session: string) => TransportBroker;
}

export interface Replacement {
  readonly session: SessionTransport;
  readonly roles: readonly RoleName[];
}

export interface SessionTransportSetup extends NativePath {
  readonly sessionId: string;
  readonly process: string;
  readonly capabilities: Omit<NativePathCapabilities, "library">;
  readonly servers: PathServers;
  readonly deliveryModes: DeliveryModes;
  readonly harness: SessionMailHarness;
  readonly told: ToldSilences;
  readonly clock: NativeClock;
  readonly clockOffset: () => number | undefined;
  readonly log: SessionMailOpening["log"];
  readonly view: () => Promise<RecordView>;
  readonly save: (payload: NativeSessionPayload) => Promise<void>;
  readonly mail: () => Promise<
    Pick<SessionMailHostSetup, "binding" | "records" | "held" | "hold" | "startsFirst" | "recordOf">
  >;
  readonly removals: NativeRemovalHost;
  readonly turnAdmission?: SessionMailHostSetup["turnAdmission"];
  readonly replaces?: Replacement | undefined;
  readonly replacedBefore?: (() => Promise<readonly string[]>) | undefined;
  readonly signIn: (tokens: NatsTokenFunctions | undefined, servers: NatsServers) => SignIn;
  readonly presence: (takes: readonly DeliveryCapability[]) => EnvoyPresence;
  readonly opened: (native: NativeSession) => void;
  readonly roleAnswered?: ((role: RoleName, isHeld: boolean) => void) | undefined;
  readonly awaitsRole?: ((role: RoleName) => boolean) | undefined;
  readonly startRelay: (input: RelayStart) => Promise<TransportConnection>;
}

export interface NativeSession {
  readonly ready: Promise<void>;
  change(
    wanted: readonly Pick<TopicChange, "topic" | "kind">[],
    when?: "unless-asked"
  ): ReturnType<MailHost["change"]>;
  saveAsked(asked: readonly string[]): Promise<void>;
  stop(): Promise<readonly StoppedMessage[]>;
  wantRole(role: RoleName, previous?: string): void;
  takeRole(role: RoleName): Promise<void>;
  tellGrant(role: RoleName, text?: string): void;
  claimUnderWay(role: RoleName): string | undefined;
  unsettled(except?: (identity: HandledIdentity) => boolean): number;
  hasRights(): boolean;
  releaseRole(role: RoleName, mode: RoleReleaseMode): ReturnType<RoleMail["release"]>;
}

export interface SessionTransport
  extends Pick<TransportPathController, "setDeliveryModes" | "sendFrame" | "onOrder" | "close"> {
  readonly sessionId: string;
  readonly earlier: readonly string[];
  readonly named: Promise<void>;
  readonly takenOver: Promise<void>;
  readonly ended: Promise<void>;
  start(): Promise<void>;
  status(): TransportPathStatus;
  native(): NativeSession | undefined;
  untilEnded(identity: HandledIdentity): Promise<void> | undefined;
  stopUnfinished(): Promise<readonly StoppedMessage[]> | undefined;
  leave(): Promise<void>;
  passOn(): SessionTransport;
  chain(): Promise<readonly ReplacedSession[]>;
  end(): Promise<HandledBefore>;
}

const epochOf = (holder: RoleHolder): bigint | undefined =>
  holder !== "not-known" && holder.result === "lease" ? holder.holder_epoch : undefined;

async function beforeAbort(work: Promise<void>, signal: AbortSignal): Promise<void> {
  const aborted = Promise.withResolvers<never>();
  const giveUp = (): void => aborted.reject(signal.reason);
  if (signal.aborted) giveUp();
  else signal.addEventListener("abort", giveUp, { once: true });
  try {
    await Promise.race([work, aborted.promise]);
  } finally {
    signal.removeEventListener("abort", giveUp);
  }
}

function reporting(signIn: SignIn, report: (isUp: boolean) => void): SignIn {
  let current: NatsConnection | undefined;
  return async (signal, need) => {
    const signedIn = await signIn(signal, need);
    const { connection } = signedIn;
    current = connection;
    const tell = (isUp: boolean): void => {
      if (current === connection) report(isUp);
    };
    void connection.closed().then(() => tell(false));
    void (async () => {
      for await (const { type } of connection.status()) {
        if (type === "disconnect") tell(false);
        else if (type === "reconnect") tell(true);
      }
    })();
    tell(true);
    return signedIn;
  };
}

export function openSessionTransport(setup: SessionTransportSetup): SessionTransport {
  const { sessionId, clock, harness, log, replaces } = setup;
  const warn = (what: string, error: unknown): void => log("warn", `${what}: ${messageFor(error)}`);
  const note = unsavedLines({
    sessionId,
    harness,
    failed: (error) => {
      if (!isClosed) warn("a line was not shown", error);
    },
  });
  const save = async (notices: readonly Notice[]): Promise<boolean> => {
    try {
      await setup.save({ notices });
      return true;
    } catch (error) {
      if (!isClosed) warn("the session's record does not name an outage", error);
      return false;
    }
  };
  const outage = createSessionOutage({ clock, note, save, told: setup.told });
  const shownIn = async (noticeIds: readonly string[]): Promise<readonly string[]> => {
    if (noticeIds.length === 0) return [];
    const { binding, records, hold } = await setup.mail();
    const lineIdentity = lineIdentityIn(sessionId);
    const shown: string[] = [];
    for (const id of noticeIds) {
      const row = await hold.ask(
        () => records.findRepeat(binding, lineIdentity(id), Math.floor(clock.now())),
        (work) => work
      );
      if (row.kind === "found") shown.push(id);
    }
    return shown;
  };
  const toldBefore = async (noticeIds: Iterable<string>): Promise<readonly string[]> => {
    const named = [...noticeIds];
    const ends = await shownIn(owedEndIds(named));
    if (ends.length > 0) void save(ends.map((id) => ({ id, text: movingWords() })));
    const all = [...named, ...ends];
    const refusals = openRefusalIds(all);
    const read = await shownIn(refusals);
    return all.filter((id) => !refusals.includes(id) || read.includes(id));
  };
  let deliveryModes = setup.deliveryModes;
  let takeOrder: TakeOrder | undefined;
  let controller: TransportPathController | undefined;
  let open:
    | { readonly session: SessionMail; readonly mail: MailHost; readonly native: NativeSession }
    | undefined;
  let ending: Promise<Ended | undefined> | undefined;
  let unfinished: Unfinished | undefined;
  let savedCards: SavedCards | undefined;
  let handledBefore: Promise<HandledBefore> | undefined;
  const capabilities = {
    ...setup.capabilities,
    library: { roleMail: true, sessionMailR7ToR11: true },
  };
  const { servers } = setup;
  const mayBeNative = canGoNative(capabilities, servers);
  let started = Promise.resolve();
  let leaving: Promise<void> | undefined;
  let hasOpened = false;
  let hasLeft = false;
  let isClosed = false;
  const earlier =
    replaces === undefined ? [] : [replaces.session.sessionId, ...replaces.session.earlier];
  let holder: SessionTransport | undefined;
  let claimsFrom: string | undefined;
  let unclaimed = replaces?.roles ?? [];
  const unanswered = new Set(unclaimed.map(roleKey));
  const claimed = Promise.withResolvers<void>();
  const answered = Promise.withResolvers<void>();
  const named = Promise.withResolvers<void>();
  const takenOver = Promise.withResolvers<void>();
  const hasEnded = Promise.withResolvers<void>();
  const closing = Promise.withResolvers<false>();
  const roleAnswered = (role: RoleName, isHeld: boolean): void => {
    unanswered.delete(roleKey(role));
    if (unanswered.size === 0) answered.resolve();
    setup.roleAnswered?.(role, isHeld);
  };
  const markOpen = (): void => {
    hasOpened = true;
    unclaimed = [];
    claimed.resolve();
  };

  const reportOf = (path: TransportPath, { signal, connection }: Start) => {
    const stands = outage.connectionOf(path);
    return (isUp: boolean): void => {
      if (signal.aborted) return;
      connection(isUp);
      stands(isUp);
      if (isUp && path === "native") open?.mail.removals?.connected();
    };
  };

  const nativeOver = (
    mail: MailHost,
    session: SessionMail,
    ready: Promise<void>,
    hasRights: () => boolean
  ): NativeSession => ({
    ready,
    hasRights,
    change: (wanted, when) => mail.change(wanted, (changes) => session.change(changes), when),
    saveAsked: (asked) => mail.saveAsked(asked),
    stop: () => mail.stop(),
    wantRole(role, previous) {
      outage.claimRole(role);
      session.want(role, previous);
    },
    async takeRole(role) {
      const epoch = epochOf(await session.holder(role));
      outage.claimRole(role);
      session.take(role, epoch);
    },
    tellGrant: (role, text) => mail.tellGrant(role, text),
    claimUnderWay: (role) => mail.claimUnderWay(role),
    unsettled: (except) => mail.unsettled(except),
    releaseRole(role, mode) {
      mail.releaseRole(role);
      return session.release(role, mode);
    },
  });

  const settlesWithin = async (work: Promise<unknown>, ms: number): Promise<boolean> => {
    const { promise, resolve } = Promise.withResolvers<false>();
    const cancel = clock.setTimer(ms, () => resolve(false));
    const isSettled = await Promise.race([work.then(() => true), promise, closing.promise]);
    cancel();
    return isSettled;
  };
  const chainOf = async (
    session: SessionTransport,
    held: SessionTransport
  ): Promise<readonly ReplacedSession[]> => {
    const chain = await session.chain();
    const isNamed = chain.some((earlier) => earlier.session === held.sessionId);
    return isNamed ? chain : [...chain, ...(await held.chain())];
  };
  const takeOver = async ({ session, roles }: Replacement): Promise<void> => {
    const left = session.leave();
    const held = session.passOn();
    const lastAnswers = held === session ? left : held.leave();
    holder = held;
    claimsFrom = held.sessionId;
    takenOver.resolve(held.ended);
    if (held !== session) {
      session.close().catch((error: unknown) => {
        warn("the replaced session, which never opened, was not closed", error);
      });
    }
    await setup.save({ replaces: await chainOf(session, held) });
    named.resolve();
    if (roles.length === 0) answered.resolve();
    const isFree = settlesWithin(held.takenOver, MOVE_WITHIN_MS);
    const hasMoved = async (): Promise<void> => {
      await isFree;
      if (await settlesWithin(claimed.promise, CLAIM_WITHIN_MS))
        await settlesWithin(Promise.all([answered.promise, lastAnswers]), CLAIM_WITHIN_MS);
    };
    handledBefore = hasMoved()
      .then(() => {
        if (holder === undefined) return "not-known" as const;
        holder = undefined;
        return held.end();
      })
      .catch((error: unknown) => {
        warn("the replaced session was not ended", error);
        return "not-known" as const;
      });
    await isFree;
  };
  const recordLeftBy = async (session: string): Promise<RecordView | "not-known" | "no record"> => {
    try {
      const opened = await (await setup.mail()).recordOf(session);
      const read = await opened?.records.read(opened.binding);
      if (read === undefined || read.kind === "absent") return "no record";
      if (read.kind === "found") return read.value;
      warn(`the record of the replaced session ${session} was not read`, read.reason);
    } catch (error) {
      warn(`the record of the replaced session ${session} was not read`, error);
    }
    return "not-known";
  };
  const chainLeftBy = async (
    session: string
  ): Promise<readonly ReplacedSession[] | "not-known" | "no record"> => {
    const left = await recordLeftBy(session);
    if (typeof left === "string") return left;
    return replacedChain(left, left.native.list === undefined ? "relay" : "native");
  };
  const nameReplacedBefore = async (
    replacedBefore: () => Promise<readonly string[]>
  ): Promise<void> => {
    const before = await replacedBefore().catch((error: unknown) => {
      warn("the sessions that this one replaces were not read", error);
      return undefined;
    });
    if (before === undefined) return;
    const { native } = await setup.view();
    const known = new Map(
      [...native.replaced, ...native.returned].map((entry) => [entry.session, entry])
    );
    const chain = new Map<string, ReplacedSession>();
    let hasNews = false;
    let isWhole = true;
    for (const session of before) {
      const saved = known.get(session);
      if (saved !== undefined && saved.connectedAt !== "not-known") {
        chain.set(session, saved);
        continue;
      }
      const left = await chainLeftBy(session);
      if (left === "not-known") isWhole = false;
      const entries =
        typeof left === "string"
          ? [
              {
                session,
                path: "relay" as const,
                connectedAt: "not-known" as const,
                ...(left === "no record" ? { owesNoLoss: true as const } : {}),
              },
            ]
          : left;
      for (const entry of entries) {
        if (chain.has(entry.session)) continue;
        chain.set(entry.session, known.get(entry.session) ?? entry);
        hasNews ||= !known.has(entry.session);
      }
    }
    if (hasNews) await setup.save({ replaces: [...chain.values()] });
    if (isWhole) named.resolve();
  };
  const noteStart = async (): Promise<void> => {
    try {
      const { startsFirst } = await setup.mail();
      await setup.save({ starts: true, ...(startsFirst ? { firstStart: "open" } : {}) });
    } catch (error) {
      warn("the start of the session was not saved", error);
    }
  };
  const noteLeaving = async (): Promise<void> => {
    await started;
    await setup
      .save({ leftId: crypto.randomUUID() })
      .catch((error: unknown) => warn("the end of the session's run was not saved", error));
  };
  const endFirstStart = async (): Promise<void> => {
    await started;
    try {
      if ((await setup.view()).native.firstStart === "open")
        await setup.save({ firstStart: "over" });
    } catch (error) {
      warn("the session's first start on the relay was not saved", error);
    }
  };
  let justLeft = replaces?.session.sessionId;
  const leaveOutReturned = async (unread: string | undefined): Promise<void> => {
    const unanswered = (await setup.view()).native.replaced.filter(
      ({ answer }) => answer === undefined
    );
    const back = new Set<string>();
    let kept = 0;
    for (const { session, leftId } of unanswered) {
      if (kept === REPLACES_MAX) break;
      if (back.has(session)) continue;
      const isUnread = leftId === undefined || session === unread;
      const left = isUnread ? undefined : await recordLeftBy(session);
      if (leftId === undefined || typeof left !== "object" || !left.native.pastLeftIds.has(leftId))
        kept += 1;
      else for (const entry of replacedChain(left, "native")) back.add(entry.session);
    }
    const returned = unanswered.map(({ session }) => session).filter((id) => back.has(id));
    if (returned.length > 0) await setup.save({ returned });
  };
  const savePathAnswer = savesPathAnswers({
    view: setup.view,
    save: setup.save,
    noticed() {
      open?.mail.showOwed();
      savedCards?.showLosses();
    },
    failed: (error) => warn("the sign-in's number was not saved", error),
  });
  const onPath: OnPath = (_session, path, place) => savePathAnswer(path, place);
  const refuseAfterLeaving = (): void => {
    if (hasLeft) throw new LoggableError("another session has taken the place of this one");
  };

  const startNative = async (given: Start): Promise<TransportConnection> => {
    let session: SessionMail | undefined;
    await unfinished?.close();
    await beforeAbort(leaveOutReturned(justLeft), given.signal);
    justLeft = undefined;
    let hasRights = false;
    let rights: Awaited<ReturnType<SignIn>>["rights"];
    const listStands = Promise.withResolvers<typeof rights>();
    const mail = await openSessionMailHost({
      ...(await setup.mail()),
      harness,
      outage,
      claimRole: (role, previous) => open?.native.wantRole(role, previous),
      roleAnswered,
      awaitsRole: setup.awaitsRole,
      earlierHere: earlier,
      note,
      clock,
      clockOffset: setup.clockOffset,
      log: (line) => log("warn", line),
      handOn: (changes) => session?.change(changes),
      removals: setup.removals,
      mailTimes: () => session?.status(),
      takes: given.takes,
      opening: given.signal,
      listStands: listStands.promise,
      turnAdmission: setup.turnAdmission,
      handledBefore,
    });
    try {
      given.signal.throwIfAborted();
      refuseAfterLeaving();
      const signIn = setup.signIn(given.tokens, given.servers);
      const signInForRights: SignIn = async (signal, need) => {
        hasRights = false;
        const signedIn = await signIn(signal, need);
        rights = signedIn.rights;
        hasRights = rights !== undefined;
        return signedIn;
      };
      session = await setup.openSessionMail({
        session: sessionId,
        process: setup.process,
        signIn: reporting(signInForRights, reportOf("native", given)),
        presence: () => setup.presence(given.takes()),
        log,
        host: mail.host,
        start: mail.options,
      });
      given.signal.throwIfAborted();
      refuseAfterLeaving();
    } catch (error) {
      try {
        await session?.close();
      } finally {
        await mail.close();
      }
      throw error;
    }
    const stopped = Promise.withResolvers<never>();
    const ready = Promise.race([session.ready, stopped.promise]);
    ready.then(
      () => listStands.resolve(rights),
      () => undefined
    );
    const native = nativeOver(mail, session, ready, () => hasRights);
    const opened = { session, mail, native };
    open = opened;
    for (const role of unclaimed) opened.native.wantRole(role, claimsFrom);
    markOpen();
    setup.opened(opened.native);
    mail.removals?.start();
    return {
      async close() {
        if (open === opened) open = undefined;
        stopped.reject(new LoggableError("this session has left Envoy's native path"));
        try {
          await (ending ?? opened.session.close());
        } finally {
          if (isClosed) await mail.close();
          else unfinished = await mail.handBack();
        }
      },
      sendFrame: (frame) => opened.session.sendFrame(frame),
      onOrder: (take) => opened.session.onOrder(take),
    };
  };

  const close = async (): Promise<void> => {
    isClosed = true;
    closing.resolve(false);
    try {
      await controller?.close();
      await unfinished?.close();
      await handledBefore;
    } finally {
      hasEnded.resolve();
    }
  };

  const transport: SessionTransport = {
    sessionId,
    earlier,
    named: named.promise,
    takenOver: takenOver.promise,
    ended: hasEnded.promise,
    async start() {
      if (mayBeNative) started = noteStart();
      if (replaces === undefined) takenOver.resolve();
      else await takeOver(replaces);
      if (setup.replacedBefore === undefined) named.resolve();
      else await nameReplacedBefore(setup.replacedBefore);
      const { native } = await setup.view();
      const told = await toldBefore(native.noticeIds);
      if (isClosed) return;
      outage.resume(told);
      controller = createTransportPath({
        context: undefined,
        capabilities,
        servers,
        firstConnectionStands: false,
        deliveryModes,
        broker: setup.broker(
          tokenPathRequest({
            capabilities,
            servers,
            firstConnectionStands: false,
            replaced: native.replaced,
          }),
          setup.sessionId
        ),
        async startRelay(given) {
          refuseAfterLeaving();
          justLeft = undefined;
          void endFirstStart();
          markOpen();
          answered.resolve();
          const cards = openSavedCards({
            sessionId,
            mail: setup.mail,
            harness,
            clock,
            view: setup.view,
            note,
            isWaiting: (identity) => unfinished?.untilEnded(identity) !== undefined,
            unfinished: () => unfinished?.ended,
            log: (line) => log("warn", line),
          });
          savedCards = cards;
          const connection = reportOf("relay", given);
          const relay = await setup
            .startRelay({ ...given, connection })
            .catch(async (error: unknown) => {
              await cards.close();
              throw error;
            });
          cards.show(rightsOf(given.tokens?.held(sessionId))?.scope);
          cards.showLosses();
          return {
            ...relay,
            async close() {
              await cards.close();
              await relay.close();
            },
          };
        },
        startNative,
        tell: outage.tellPath,
        onPath,
        onError: (error) => warn("the session's path to Envoy failed", error),
      });
      if (takeOrder !== undefined) controller.onOrder(takeOrder);
      await controller.start();
    },
    status: () => controller?.status() ?? { kind: isClosed ? "closed" : "disconnected" },
    native: () => open?.native,
    untilEnded: (identity) => unfinished?.untilEnded(identity) ?? savedCards?.untilEnded(identity),
    stopUnfinished() {
      const stops = [unfinished?.stop(), savedCards?.stop()].filter((stop) => stop !== undefined);
      if (stops.length === 0) return undefined;
      return Promise.all(stops).then((ends) => ends.flat());
    },
    async setDeliveryModes(modes) {
      deliveryModes = modes;
      await controller?.setDeliveryModes(modes);
    },
    sendFrame: (frame) => controller?.sendFrame(frame) ?? false,
    onOrder(take) {
      takeOrder = take;
      controller?.onOrder(take);
    },
    async leave() {
      hasLeft = true;
      if (mayBeNative) leaving ??= noteLeaving();
      await Promise.all([open?.mail.leave() ?? unfinished?.ended, leaving]);
    },
    passOn() {
      if (holder === undefined || hasOpened) return transport;
      const passed = holder;
      holder = undefined;
      return passed;
    },
    async chain() {
      if (leaving !== undefined) await settlesWithin(leaving, MOVE_WITHIN_MS);
      const view = await setup.view().catch((error: unknown) => {
        warn("the record of a session that another one replaces was not read", error);
        return undefined;
      });
      const path = open === undefined ? "relay" : "native";
      return view === undefined
        ? [sessionId, ...earlier].map(
            (session): ReplacedSession => ({ session, path, connectedAt: "not-known" })
          )
        : replacedChain(view, path);
    },
    async end() {
      if (open !== undefined)
        ending = open.session.end(END_WITHIN_MS, "replaced").catch((error: unknown) => {
          warn("the session's end at Envoy failed", error);
          return undefined;
        });
      const ended = await ending;
      await close();
      return ended?.handled ?? "not-known";
    },
    close,
  };
  return transport;
}
