import type { DeliveryCapability } from "@legion/contracts";
import type { EnvoyPresence, RoleReleaseMode } from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import { LoggableError, messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import type { RoleName, SessionMailHost, TopicChange } from "../native/host";
import type { RoleHolder, RoleMail } from "../native/role-mail";
import type {
  Ended,
  OpenSessionMail,
  SessionMail,
  SessionMailOpening,
} from "../native/session-mail";
import type { NatsTokenFunctions } from "../nats-credential";
import type { RecordView } from "./records";
import { type NativeSessionPayload, type ReplacedSession, replacedChain } from "./records-native";
import {
  type HandledBefore,
  type OpenSessionMail as MailHost,
  openSessionMailHost,
  type SessionMailHarness,
  type SessionMailHostSetup,
  type StoppedMessage,
  unsavedLines,
} from "./session-mail-host";
import { createSessionOutage, roleKey, type ToldSilences } from "./session-outage";
import {
  createTransportPath,
  type DeliveryModes,
  type NativePathCapabilities,
  type TokenPathRequest,
  type TransportBroker,
  type TransportConnection,
  type TransportFactoryInput,
  type TransportPath,
  type TransportPathController,
  type TransportPathStatus,
  tokenPathRequest,
} from "./transport-path";

const END_WITHIN_MS = 5_000;
const CLAIM_WITHIN_MS = 5_000;

type SignIn = SessionMailOpening["signIn"];
type Start = TransportFactoryInput<undefined>;

export type RelayStart = Omit<Start, "context">;

export interface NativePath {
  readonly openSessionMail: OpenSessionMail;
  readonly broker: (request: TokenPathRequest) => TransportBroker;
}

export interface Replacement {
  readonly session: SessionTransport;
  readonly role?: RoleName | undefined;
  readonly save: (payload: NativeSessionPayload) => Promise<void>;
}

export interface SessionTransportSetup extends NativePath {
  readonly sessionId: string;
  readonly process: string;
  readonly capabilities: Omit<NativePathCapabilities, "library">;
  readonly deliveryModes: DeliveryModes;
  readonly harness: SessionMailHarness;
  readonly told: ToldSilences;
  readonly clock: NativeClock;
  readonly log: SessionMailOpening["log"];
  readonly view: () => Promise<RecordView>;
  readonly mail: () => Promise<
    Pick<
      SessionMailHostSetup,
      | "binding"
      | "records"
      | "hold"
      | "storeSilentMs"
      | "startsFirst"
      | "record"
      | "endedHere"
      | "recordOf"
    >
  >;
  readonly replaces?: Replacement | undefined;
  readonly signIn: (tokens: NatsTokenFunctions | undefined) => SignIn;
  readonly presence: (takes: readonly DeliveryCapability[]) => EnvoyPresence;
  readonly startRelay: (input: RelayStart) => Promise<TransportConnection>;
}

export interface NativeSession {
  readonly firstList: Promise<void>;
  change(wanted: readonly Pick<TopicChange, "topic" | "kind">[]): Promise<void>;
  stop(): Promise<readonly StoppedMessage[]>;
  wantRole(role: RoleName, previous?: string): void;
  takeRole(role: RoleName): Promise<void>;
  releaseRole(role: RoleName, mode: RoleReleaseMode): ReturnType<RoleMail["release"]>;
}

export interface SessionTransport
  extends Pick<TransportPathController, "setDeliveryModes" | "sendFrame" | "onOrder" | "close"> {
  readonly sessionId: string;
  start(): Promise<void>;
  status(): TransportPathStatus;
  native(): NativeSession | undefined;
  leave(): void;
  chain(): Promise<readonly ReplacedSession[]>;
  end(): Promise<HandledBefore>;
}

const epochOf = (holder: RoleHolder): bigint | undefined =>
  holder !== "not-known" && holder.result === "lease" ? holder.holder_epoch : undefined;

function reporting(signIn: SignIn, report: (isUp: boolean) => void): SignIn {
  let current: NatsConnection | undefined;
  return async (signal) => {
    const signedIn = await signIn(signal);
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
  const outage = createSessionOutage({ clock, note, told: setup.told });
  let deliveryModes = setup.deliveryModes;
  let takeOrder: ((order: Uint8Array) => void) | undefined;
  let controller: TransportPathController | undefined;
  let open:
    | { readonly session: SessionMail; readonly mail: MailHost; readonly native: NativeSession }
    | undefined;
  let ending: Promise<Ended | undefined> | undefined;
  let handledBefore: Promise<HandledBefore> | undefined;
  let hasLeft = false;
  let isClosed = false;
  let movedRole = replaces?.role;
  const claim = Promise.withResolvers<void>();
  const claimIsOver = (): void => {
    movedRole = undefined;
    claim.resolve();
  };

  const reportOf = (path: TransportPath, { signal, connection }: Start) => {
    const stands = outage.connectionOf(path);
    return (isUp: boolean): void => {
      if (signal.aborted) return;
      connection(isUp);
      stands(isUp);
    };
  };

  const nativeOver = (mail: MailHost, session: SessionMail): NativeSession => ({
    firstList: mail.firstList,
    change: (wanted) => mail.change(wanted, (changes) => session.change(changes)),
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
    releaseRole(role, mode) {
      mail.releaseRole(role);
      return session.release(role, mode);
    },
  });

  const hearingTheClaim = (host: SessionMailHost): SessionMailHost => ({
    ...host,
    tell(role, notice) {
      host.tell(role, notice);
      const isAnswer =
        notice.kind === "held" || notice.kind === "lost" || notice.kind === "not-allowed";
      if (isAnswer && movedRole !== undefined && roleKey(role) === roleKey(movedRole))
        claimIsOver();
    },
  });
  const takeOver = async ({ session, role, save }: Replacement): Promise<void> => {
    session.leave();
    await save({ replaces: await session.chain() });
    if (role === undefined) claimIsOver();
    const cancel = clock.setTimer(CLAIM_WITHIN_MS, claimIsOver);
    handledBefore = claim.promise
      .then(() => {
        cancel();
        return session.end();
      })
      .catch((error: unknown) => {
        warn("the replaced session was not ended", error);
        return "not-known" as const;
      });
  };
  const refuseAfterLeaving = (): void => {
    if (hasLeft) throw new LoggableError("another session has taken the place of this one");
  };

  const startNative = async (given: Start): Promise<TransportConnection> => {
    let session: SessionMail | undefined;
    const mail = await openSessionMailHost({
      ...(await setup.mail()),
      harness,
      outage,
      claimRole: (role) => open?.native.wantRole(role),
      note,
      clock,
      log: (line) => log("warn", line),
      mailTimes: () => session?.status() ?? {},
      opening: given.signal,
      handledBefore,
    });
    try {
      given.signal.throwIfAborted();
      refuseAfterLeaving();
      session = setup.openSessionMail({
        session: sessionId,
        process: setup.process,
        signIn: reporting(setup.signIn(given.tokens), reportOf("native", given)),
        presence: () => setup.presence(given.takes()),
        log,
        host: hearingTheClaim(mail.host),
        start: mail.options,
      });
    } catch (error) {
      mail.close();
      throw error;
    }
    const opened = { session, mail, native: nativeOver(mail, session) };
    open = opened;
    if (movedRole !== undefined) opened.native.wantRole(movedRole, replaces?.session.sessionId);
    return {
      async close() {
        if (open === opened) open = undefined;
        try {
          await (ending ?? opened.session.close());
        } finally {
          mail.close();
        }
      },
      sendFrame: (frame) => opened.session.sendFrame(frame),
      onOrder: (take) => opened.session.onOrder(take),
    };
  };

  const close = async (): Promise<void> => {
    isClosed = true;
    claimIsOver();
    await controller?.close();
    await handledBefore;
  };

  return {
    sessionId,
    async start() {
      if (replaces !== undefined) await takeOver(replaces);
      const { native } = await setup.view();
      if (isClosed) return;
      const capabilities = {
        ...setup.capabilities,
        library: { roleMail: true, sessionMailR7ToR11: true },
      };
      controller = createTransportPath({
        context: undefined,
        capabilities,
        firstConnectionStands: false,
        deliveryModes,
        broker: setup.broker(
          tokenPathRequest({
            capabilities,
            firstConnectionStands: false,
            replaced: native.replaced,
          })
        ),
        async startRelay(given) {
          refuseAfterLeaving();
          claimIsOver();
          return setup.startRelay({ ...given, connection: reportOf("relay", given) });
        },
        startNative,
        tell: outage.tellPath,
        onError: (error) => warn("the session's path to Envoy failed", error),
      });
      if (takeOrder !== undefined) controller.onOrder(takeOrder);
      await controller.start();
    },
    status: () => controller?.status() ?? { kind: isClosed ? "closed" : "disconnected" },
    native: () => open?.native,
    async setDeliveryModes(modes) {
      deliveryModes = modes;
      await controller?.setDeliveryModes(modes);
    },
    sendFrame: (frame) => controller?.sendFrame(frame) ?? false,
    onOrder(take) {
      takeOrder = take;
      controller?.onOrder(take);
    },
    leave() {
      hasLeft = true;
      open?.mail.leave();
    },
    chain: async () => replacedChain(await setup.view(), open === undefined ? "relay" : "native"),
    async end() {
      if (open !== undefined)
        ending = open.session.end(END_WITHIN_MS).catch((error: unknown) => {
          warn("the session's end at Envoy failed", error);
          return undefined;
        });
      const ended = await ending;
      await close();
      return ended?.handled ?? "not-known";
    },
    close,
  };
}
