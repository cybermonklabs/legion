import {
  type CanonicalScope,
  type EnvoyPresence,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import { LoggableError } from "../errors";
import { NatsListHeldError } from "../nats-connection";
import { type NativeClock, systemClock } from "./clock";
import { MailAgentStream } from "./mail-agent-stream";
import type { PathNeed, SignedIn, SignIn } from "./mail-connection";
import { MailDial } from "./mail-dial";
import { MailLink } from "./mail-link";
import { failureText } from "./mail-log";
import type { SessionMail, SessionMailWire } from "./mail-options";
import { type OtherPath, OtherPathError } from "./mail-path";
import { SignInRequests } from "./mail-sign-in";
import type { NativeMail, NativeMailOptions } from "./native-mail";
import { OwnSends } from "./own-sends";
import { type FittedPresence, fittingPresence } from "./presence";
import type { SessionUnder } from "./session-rights";

const STOOD_MS = 10_000;

export interface MailLinksOptions {
  readonly session: string;
  readonly process: string;
  readonly signIn: SignIn;
  readonly need?: PathNeed;
  readonly presence: () => EnvoyPresence;
  readonly log: NativeMailOptions["log"];
  readonly sendLog?: NativeMailOptions["log"] | undefined;
  readonly clock?: NativeClock | undefined;
  readonly random?: (() => number) | undefined;
}

interface Current {
  readonly connection: NatsConnection;
  readonly link: MailLink | undefined;
  readonly under: SessionUnder | undefined;
  readonly since: number;
  readonly unfollow: (() => void) | undefined;
  readonly refresh: SignedIn["refresh"];
  readonly otherPath: SignedIn["otherPath"];
  readonly ownSends: SignedIn["ownSends"];
}

type Mail = Pick<
  NativeMail,
  "up" | "heartbeatUp" | "down" | "rightsEnd" | "rights" | "noRights" | "push"
> &
  Partial<Pick<NativeMail, "live" | "written" | "signInRefused" | "pathUnknown" | "oldPath">>;

const unfailing =
  (log: MailLinksOptions["log"]): MailLinksOptions["log"] =>
  (level, text) => {
    try {
      log(level, text);
    } catch {
      return;
    }
  };

export class MailLinks implements SessionMailWire {
  readonly #options: MailLinksOptions;
  readonly #clock: NativeClock;
  readonly #presence: () => FittedPresence;
  readonly #dial: MailDial;
  readonly #signIns: SignInRequests;
  readonly #stream: MailAgentStream;
  readonly #sends: OwnSends;
  readonly #stood = new Set<() => void>();
  #mail: Mail | undefined;
  #current: Current | undefined;
  #connecting = false;
  #changed = false;
  #rightsEnded = false;
  #isRefused = false;
  #isDown = false;
  readonly #unknownTold = new Set<string>();
  #isOver = false;
  #capabilities: readonly string[] = [];

  constructor(options: MailLinksOptions) {
    const { clock = systemClock, random = Math.random } = options;
    this.#options = options;
    this.#clock = clock;
    this.#presence = fittingPresence(options.presence, this.#log);
    this.#dial = new MailDial(clock, random);
    this.#stream = new MailAgentStream(
      options.session,
      () => this.#mailLink,
      (error) => this.#warn("the host failed on an order to the live view", error)
    );
    this.#sends = new OwnSends({
      session: options.session,
      presence: this.#presence,
      clock,
      log: options.sendLog === undefined ? this.#log : unfailing(options.sendLog),
      isAllowed: () => this.#current?.ownSends?.() === true,
    });
    this.#signIns = new SignInRequests(
      clock,
      random,
      (signal) => this.#refresh(signal),
      (error) => this.#warn("the session could not sign in again", error)
    );
  }

  get sends(): SessionMail["sends"] {
    return this.#sends;
  }

  start(mail: Mail): void {
    this.#mail = mail;
    mail.down();
    void this.#connect();
  }

  capabilities = (): readonly string[] => this.#capabilities;

  get #mailLink(): MailLink | undefined {
    return this.#mail && this.#current?.link;
  }

  send: SessionMailWire["send"] = (request, answer) =>
    this.#mailLink?.send(request, answer) ?? (() => {});

  ask: SessionMailWire["ask"] = (request, answer, malformed) =>
    this.#mailLink?.ask(request, answer, malformed) ?? (() => {});

  beat: SessionMailWire["beat"] = (end, answer, mail) =>
    this.#mailLink?.beat(end, answer, mail) ?? (() => {});

  signInAgain = (done: () => void): void => this.#signIns.ask(done);

  sendFrame: SessionMail["sendFrame"] = (frame) => this.#stream.sendFrame(frame);

  onOrder: SessionMail["onOrder"] = (take) => this.#stream.onOrder(take);

  close = (): void => {
    const closed = this.#sends.close();
    if (this.#sends.isEmpty) {
      this.#end();
      return;
    }
    this.#mail = undefined;
    this.#current?.link?.endMail();
    void closed.then(() => this.#end());
  };

  #end(): void {
    if (this.#isOver) return;
    this.#isOver = true;
    this.#signIns.close();
    this.#dial.close();
    const left = this.#current;
    this.#current = undefined;
    if (left !== undefined) this.#leave(left);
  }

  #leave({ connection, link, unfollow }: Pick<Current, "connection" | "link" | "unfollow">): void {
    try {
      unfollow?.();
    } catch (error) {
      this.#warn("the renewal of a token did not stop", error);
    }
    this.#close(link ?? connection);
  }

  #close(open: { close(): Promise<void> }): void {
    open.close().catch((error: unknown) => this.#warn("a connection did not close", error));
  }

  readonly #log = unfailing((level, text) => this.#options.log(level, text));

  #warn(what: string, error: unknown): void {
    this.#log("warn", `${what}: ${failureText(error)}`);
  }

  async #refresh(signal: AbortSignal): Promise<void> {
    for (;;) {
      if (this.#connecting) await this.#nextConnection(signal);
      const current = this.#current;
      if (current?.refresh === undefined) return;
      const hasSameRights = await current.refresh(signal);
      if (this.#connecting || this.#current !== current) continue;
      if (hasSameRights) return;
      this.#rightsEnd(current.link);
      await this.#nextConnection(signal);
      return;
    }
  }

  async #nextConnection(signal: AbortSignal): Promise<void> {
    signal.throwIfAborted();
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    const abort = () => reject(signal.reason);
    this.#stood.add(resolve);
    signal.addEventListener("abort", abort, { once: true });
    try {
      await promise;
    } finally {
      signal.removeEventListener("abort", abort);
      this.#stood.delete(resolve);
    }
  }

  #rightsEnd(link: MailLink | undefined): void {
    if (link !== undefined) {
      this.#rightsEnded = true;
      this.#sends.disconnected();
      this.#mail?.rightsEnd();
    }
    void this.#connect();
  }

  async #connect(isLost = false): Promise<void> {
    if (this.#connecting && isLost) return;
    this.#changed = true;
    if (this.#connecting) return;
    this.#connecting = true;
    const { since = Number.NEGATIVE_INFINITY } = this.#current ?? {};
    if (this.#current !== undefined && this.#clock.now() - since >= STOOD_MS) this.#dial.stood();
    else if (isLost) await this.#dial.pause();
    while (this.#changed && !this.#isOver) {
      this.#changed = false;
      let signedIn: SignedIn | undefined;
      try {
        signedIn = await this.#dial.signIn((signal) =>
          this.#options.signIn(signal, this.#options.need)
        );
        this.#take(signedIn);
      } catch (error) {
        if (signedIn !== undefined) this.#close(signedIn.connection);
        if (this.#isOver) break;
        this.#changed = true;
        await this.#pauseAfter(error);
      }
    }
    this.#connecting = false;
  }

  #pauseAfter(error: unknown): Promise<void> {
    if (error instanceof OtherPathError) return this.#waitForPath(error);
    this.#warn("the session has no connection for its roles, and dials again", error);
    if (!(error instanceof NatsListHeldError)) return this.#dial.pause();
    if (!this.#isRefused) this.#mail?.signInRefused?.(error.listDiffers);
    this.#isRefused = true;
    return this.#dial.pauseAfterRefusal();
  }

  async #waitForPath(error: OtherPathError): Promise<void> {
    const { path } = error;
    if (path.kind === "old") {
      this.#sends.giveUp();
      this.close();
      this.#mail?.oldPath?.();
      return;
    }
    this.#warn("the session has no connection, and asks for its path again", error);
    if (!this.#unknownTold.has(path.reason)) {
      this.#unknownTold.add(path.reason);
      this.#mail?.pathUnknown?.(path.reason);
    }
    await this.#dial.pauseAfterRefusal();
  }

  #otherPath(ofToken: SignedIn["otherPath"]): OtherPath | undefined {
    return this.#options.need === undefined ? undefined : ofToken?.();
  }

  #closeOnOtherPath(): void {
    const current = this.#current;
    if (current === undefined || !this.#isDown) return;
    if (this.#otherPath(current.otherPath) !== undefined)
      this.#close(current.link ?? current.connection);
  }

  #take(signedIn: SignedIn): void {
    const { connection, rights, ownSends, follow, refresh, otherPath } = signedIn;
    const path = this.#otherPath(otherPath);
    if (path !== undefined) throw new OtherPathError(path);
    if (connection.isClosed())
      throw new LoggableError("the connection closed before it could be used");
    if (this.#isOver || !signedIn.current()) {
      this.#changed = true;
      this.#close(connection);
      return;
    }
    let current: Current | undefined;
    let isStale = false;
    const isCurrent = () => current !== undefined && this.#current === current;
    const link = rights && this.#linkOver(signedIn, rights, isCurrent);
    const unfollow = follow?.(
      () => {
        isStale = true;
        if (isCurrent()) this.#rightsEnd(link);
      },
      () => {
        if (isCurrent()) this.#closeOnOtherPath();
      }
    );
    if (isStale || this.#isOver) {
      this.#changed = true;
      this.#leave({ connection, link, unfollow });
      return;
    }
    const under = rights && {
      context_id: tokenAnswerContextId(rights, this.#options.session),
      rights,
    };
    const since = this.#clock.now();
    current = { connection, link, under, since, unfollow, refresh, otherPath, ownSends };
    void connection.closed().then(() => {
      if (!isCurrent()) return;
      if (link !== undefined) {
        this.#sends.disconnected();
        this.#mail?.down();
      }
      void this.#connect(true);
    });
    const before = this.#current;
    const isKept = link !== undefined || follow !== undefined;
    this.#current = isKept ? current : undefined;
    this.#rightsEnded = false;
    this.#isRefused = false;
    this.#isDown = false;
    this.#unknownTold.clear();
    this.#dial.accepted();
    if (this.#mail === undefined) link?.endMail();
    this.#stream.listen();
    this.#tellMail(before, current);
    if (link === undefined) this.#sends.noRights();
    else if (isCurrent()) this.#sends.connected(link);
    if (before !== undefined) this.#leave(before);
    if (!isKept) this.#leave(current);
    for (const stands of this.#stood) stands();
  }

  #tellMail(before: Current | undefined, now: Current): void {
    if (now.link === undefined) {
      if (before !== undefined && before.link === undefined) return;
      if (before !== undefined) this.#mail?.down();
      if (!this.#isOver) this.#mail?.noRights();
    } else if (before !== undefined && before.under?.context_id !== now.under?.context_id)
      this.#mail?.rights(now.under);
    else {
      if (before !== undefined) this.#mail?.down();
      if (!this.#isOver) this.#up(now.under);
    }
  }

  #up(under: SessionUnder | undefined): void {
    if (this.#rightsEnded) this.#mail?.heartbeatUp();
    else this.#mail?.up(under);
  }

  #linkOver(
    { connection, pathChange }: SignedIn,
    rights: CanonicalScope,
    isCurrent: () => boolean
  ): MailLink {
    const { session, process } = this.#options;
    const link = new MailLink({
      connection,
      rights,
      session,
      process,
      pathChange,
      presence: this.#presence,
      written: (capabilities) => {
        this.#capabilities = capabilities;
        this.#mail?.written?.(capabilities);
      },
      up: () => {
        if (!isCurrent()) return;
        this.#isDown = false;
        this.#up(this.#current?.under);
        if (!this.#rightsEnded) this.#sends.connected(link);
      },
      down: () => {
        if (!isCurrent()) return;
        this.#isDown = true;
        this.#sends.disconnected();
        this.#mail?.down();
        this.#closeOnOtherPath();
      },
      push: (role, epoch) => {
        if (isCurrent()) this.#mail?.push(role, epoch);
      },
      live: (event) => {
        if (isCurrent()) this.#mail?.live?.(event);
      },
      refused: (subject) => {
        if (isCurrent()) this.#sends.refusedAt(subject);
      },
      warn: (text) => this.#log("warn", text),
    });
    return link;
  }
}
