import type { DeliveryCapability } from "@legion/contracts";
import type { EnvoyPresence, RoleReleaseMode } from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import { messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import type { RoleName, TopicChange } from "../native/host";
import type { RoleHolder, RoleMail } from "../native/role-mail";
import type {
  Ended,
  OpenSessionMail,
  SessionMail,
  SessionMailOpening,
} from "../native/session-mail";
import type { NatsTokenFunctions } from "../nats-credential";
import type { RecordView } from "./records";
import { type NativeSessionPayload, replacedChain } from "./records-native";
import {
  type OpenSessionMail as MailHost,
  openSessionMailHost,
  type SessionMailHarness,
  type SessionMailHostSetup,
  type StoppedMessage,
  unsavedLines,
} from "./session-mail-host";
import { createSessionOutage, type ToldSilences } from "./session-outage";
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

type SignIn = SessionMailOpening["signIn"];
type Start = TransportFactoryInput<undefined>;

export type RelayStart = Omit<Start, "context">;

export interface NativePath {
  readonly openSessionMail: OpenSessionMail;
  readonly broker: (request: TokenPathRequest) => TransportBroker;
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
      | "handledBefore"
      | "endedHere"
    >
  >;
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
  start(): Promise<void>;
  status(): TransportPathStatus;
  native(): NativeSession | undefined;
  replacedBy(save: (payload: NativeSessionPayload) => Promise<void>): Promise<readonly string[]>;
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
  const { sessionId, clock, harness, log } = setup;
  const warn = (what: string, error: unknown): void => log("warn", `${what}: ${messageFor(error)}`);
  const note = unsavedLines({
    sessionId,
    harness,
    failed: (error) => {
      if (!isClosed) warn("a line was not shown", error);
    },
  });
  const outage = createSessionOutage({ clock, note, told: setup.told });
  let deliveryModes: DeliveryModes =
    setup.deliveryModes.kind === "pending" ? { kind: "known", takes: [] } : setup.deliveryModes;
  let takeOrder: ((order: Uint8Array) => void) | undefined;
  let controller: TransportPathController | undefined;
  let open: { readonly session: SessionMail; readonly native: NativeSession } | undefined;
  let ending: Promise<Ended> | undefined;
  let isClosed = false;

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
    });
    try {
      given.signal.throwIfAborted();
      session = setup.openSessionMail({
        session: sessionId,
        process: setup.process,
        signIn: reporting(setup.signIn(given.tokens), reportOf("native", given)),
        presence: () => setup.presence(given.takes()),
        log,
        host: mail.host,
        start: mail.options,
      });
    } catch (error) {
      mail.close();
      throw error;
    }
    const opened = { session, native: nativeOver(mail, session) };
    open = opened;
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
    await controller?.close();
  };

  return {
    async start() {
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
        startRelay: (given) => setup.startRelay({ ...given, connection: reportOf("relay", given) }),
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
    async replacedBy(save) {
      const native = open;
      const path = native === undefined ? "relay" : "native";
      await save({ replaces: replacedChain(await setup.view(), path) });
      if (native !== undefined && open === native)
        ending = native.session.end(END_WITHIN_MS).catch((error: unknown) => {
          warn("the session's end at Envoy failed", error);
          return { handled: [] };
        });
      const ended = await ending;
      await close();
      return ended?.handled ?? [];
    },
    close,
  };
}
