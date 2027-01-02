import {
  agentSend,
  agentSendOutcome,
  type CanonicalScope,
  type EnvoyPresence,
  type RoleDeliveryMode,
  roleSend,
  roleSendOutcome,
  SESSION_SEND_ANSWER_WAIT_MS,
  SESSION_SEND_CLOSE_WAIT_MS,
  type SessionSend,
  type SessionSendOutcome,
  type SessionSendRefusal,
  SessionSendRefused,
  type SessionSendReply,
  type SessionSendText,
  type SessionSendWait,
  sessionSendFits,
  sessionSendLine,
  sessionSendPauseMs,
  teamSend,
} from "@legion/contracts/envoy-native";
import { InvalidArgumentError } from "@nats-io/nats-core";
import type { NativeClock } from "./clock";
import { failureText } from "./mail-log";
import { randomToken } from "./reply-inbox";

/** Who gets a message: an agent or the readers of a team's topic, through the log, or a role, through the role service. */
export type SendTarget =
  | { readonly kind: "agent"; readonly session: string; readonly project?: string }
  | { readonly kind: "team"; readonly topic: string }
  | {
      readonly kind: "role";
      readonly project: string;
      readonly role: string;
      readonly delivery_mode?: RoleDeliveryMode;
    };

export interface SendRequest {
  readonly to: SendTarget;
  readonly said: SessionSendText;
  /** The sender's own name for the message. A second call with it for the same target sends no second message. */
  readonly key?: string;
  /** The address of the task subagent that speaks. */
  readonly subagent?: string;
  /** The roles that the session holds, as the reader sees them. */
  readonly roles?: readonly string[];
}

interface Doubt {
  /** A try of the message had no answer, so the message may be stored all the same. */
  readonly may_be_stored?: true;
}

/** A message that the library stopped trying to send. */
export interface GivenUpSend extends Doubt {
  readonly id: string;
  readonly outcome: "given-up";
  readonly to: SendTarget;
  readonly reason: string;
}

/** The last word about a message. `detail` says more about a refusal by the form, and holds nothing of the message. */
export type SendEnd =
  | ({ readonly id: string; readonly detail?: string } & Doubt &
      Exclude<SessionSendOutcome, { readonly outcome: "again" }>)
  | GivenUpSend;

/** With `kept` the library goes on sending the message by itself, and `later` has the last word about it. */
export type SendAnswer =
  | SendEnd
  | {
      readonly id: string;
      readonly outcome: "kept";
      readonly reason: string;
      readonly later: Promise<SendEnd>;
    };

/** The messages that the session stores itself. */
export interface SessionSends {
  /** Whether the stack lets the session store its own messages. Where it does not, they go through the listener. */
  readonly isAllowed: boolean;
  /** It answers within ten seconds, and at once where there is no connection. It rejects for nothing that the hub says. */
  send(request: SendRequest): Promise<SendAnswer>;
  /**
   * Takes no more messages, and answers once nothing is kept or the time is over, with the messages it gave up.
   * The session's connection stays until then, also after the end of its mail. The end of the mail calls it
   * with the longest time where the host has not.
   */
  close(withinMs?: number): Promise<readonly GivenUpSend[]>;
}

export type SendWay = SendTarget["kind"];

export interface SendLink {
  readonly rights: CanonicalScope;
  readonly context: string;
  /** `answer` can come more than once, until the function that it returns is called. */
  post(
    way: SendWay,
    word: string,
    send: SessionSend,
    answer: (reply: SessionSendReply) => void
  ): () => void;
}

export interface OwnSendsOptions {
  readonly session: string;
  readonly presence: () => EnvoyPresence;
  readonly clock: NativeClock;
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly isAllowed: () => boolean;
}

interface Open {
  readonly id: string;
  readonly to: SendTarget;
  readonly form: (rights: CanonicalScope) => SessionSend;
  readonly first: Promise<SendAnswer>;
  readonly answer: (answer: SendAnswer) => void;
  formed: { readonly send: SessionSend; readonly context: string } | undefined;
  bytes: number;
  tries: number;
  notBefore: number;
  isPosted: boolean;
  isInDoubt: boolean;
  reason: string;
  later: ((end: SendEnd) => void) | undefined;
  cancel: () => void;
  forget: () => void;
}

const KEYS_REMEMBERED = 1_000;
const STORED_NOTHING: string = "stream_full" satisfies SessionSendWait;
const nothing = (): void => {};
const doubtOf = ({ isPosted, isInDoubt }: Open): Doubt =>
  isPosted || isInDoubt ? { may_be_stored: true } : {};
const sizeOf = (text: string): number => new TextEncoder().encode(text).length;

export class OwnSends implements SessionSends {
  readonly #options: OwnSendsOptions;
  readonly #open = new Map<string, Open>();
  readonly #ids = new Map<string, string>();
  readonly #givenUp: GivenUpSend[] = [];
  readonly #closed = Promise.withResolvers<readonly GivenUpSend[]>();
  #bytes = 0;
  #link: SendLink | undefined;
  #under: Pick<SendLink, "rights" | "context"> | undefined;
  #hasNoRights = false;
  #closeBy: number | undefined;
  #cancelClose = nothing;

  constructor(options: OwnSendsOptions) {
    this.#options = options;
  }

  get isAllowed(): boolean {
    return !this.#hasNoRights && this.#options.isAllowed();
  }

  get isEmpty(): boolean {
    return this.#open.size === 0;
  }

  send = async (request: SendRequest): Promise<SendAnswer> => {
    const id = this.#idOf(request);
    const standing = this.#open.get(id);
    if (standing !== undefined) return standing.first;
    const refused = (reason: SessionSendRefusal, detail?: string): SendAnswer => ({
      id,
      outcome: "refused",
      reason,
      ...(detail === undefined ? {} : { detail }),
    });
    if (this.#closeBy !== undefined) return refused("closing");
    if (this.#hasNoRights) return refused("not_allowed");
    const form = this.#formOf(id, request);
    let formed: Open["formed"];
    try {
      formed = this.#under && { send: form(this.#under.rights), context: this.#under.context };
    } catch (error) {
      if (error instanceof SessionSendRefused) return refused(error.reason, error.message);
      throw error;
    }
    const bytes = sizeOf(formed?.send.body ?? request.said.text);
    if (!sessionSendFits(this.#open.size, this.#bytes, bytes)) return refused("full");
    const first = Promise.withResolvers<SendAnswer>();
    const open: Open = {
      id,
      to: request.to,
      form,
      first: first.promise,
      answer: first.resolve,
      formed,
      bytes,
      tries: 0,
      notBefore: 0,
      isPosted: false,
      isInDoubt: false,
      reason: "unavailable" satisfies SessionSendWait,
      later: undefined,
      cancel: nothing,
      forget: nothing,
    };
    this.#open.set(id, open);
    this.#bytes += bytes;
    if (this.#link === undefined) this.#keep(open);
    else this.#try(open);
    return first.promise;
  };

  close = (withinMs = SESSION_SEND_CLOSE_WAIT_MS): Promise<readonly GivenUpSend[]> => {
    const { clock } = this.#options;
    const by = clock.now() + withinMs;
    if (by < (this.#closeBy ?? Number.POSITIVE_INFINITY)) {
      this.#closeBy = by;
      this.#cancelClose();
      this.#cancelClose = clock.setTimer(withinMs, () => this.giveUp());
    }
    this.#lookForClose();
    return this.#closed.promise;
  };

  giveUp(): void {
    for (const open of [...this.#open.values()]) {
      const { id, to, reason } = open;
      const end: GivenUpSend = { id, outcome: "given-up", to, reason, ...doubtOf(open) };
      if (this.#closeBy !== undefined) this.#givenUp.push(end);
      this.#end(open, end);
    }
  }

  connected(link: SendLink): void {
    const { rights, context } = link;
    this.#link = link;
    this.#under = { rights, context };
    this.#hasNoRights = false;
    for (const open of [...this.#open.values()]) this.#try(open);
  }

  disconnected(): void {
    this.#link = undefined;
    for (const open of this.#open.values()) {
      this.#rest(open);
      this.#keep(open);
    }
  }

  noRights(): void {
    this.#hasNoRights = true;
    this.disconnected();
  }

  refusedAt(subject: string): void {
    for (const open of [...this.#open.values()])
      if (open.formed?.send.subject === subject) {
        open.isPosted = false;
        this.#refuse(open, "outside_grant");
      }
  }

  #idOf({ to, key }: SendRequest): string {
    if (key === undefined) return randomToken();
    const name = JSON.stringify([to, key]);
    const id = this.#ids.get(name) ?? randomToken();
    this.#ids.delete(name);
    this.#ids.set(name, id);
    for (const oldest of this.#ids.keys()) {
      if (this.#ids.size <= KEYS_REMEMBERED) break;
      this.#ids.delete(oldest);
    }
    return id;
  }

  #formOf(id: string, { to, said, key, subagent, roles }: SendRequest): Open["form"] {
    const { session, presence, clock } = this.#options;
    const { machine_id: machine, dir: cwd, title } = presence();
    const names = { id, at: Math.floor(clock.now()), ...(key === undefined ? {} : { key }) };
    return (rights) => {
      const sender = {
        session,
        rights,
        machine,
        cwd,
        title,
        ...(subagent === undefined ? {} : { subagent }),
        ...(roles === undefined ? {} : { roles }),
      };
      switch (to.kind) {
        case "agent":
          return agentSend(sender, to, said, names);
        case "team":
          return teamSend(sender, to.topic, said, names);
        case "role":
          return roleSend(sender, to, said, names);
      }
    };
  }

  #try(open: Open): void {
    this.#rest(open);
    const link = this.#link;
    if (link === undefined) return;
    const wait = open.notBefore - this.#options.clock.now();
    if (wait > 0) {
      this.#at(wait, open, () => this.#try(open));
      return;
    }
    const send = this.#formed(open, link);
    if (send === undefined) return;
    open.isPosted = true;
    try {
      open.forget = link.post(open.to.kind, open.id, send, (reply) => this.#hear(open, reply));
    } catch (error) {
      open.isPosted = false;
      if (error instanceof InvalidArgumentError) this.#refuse(open, "too_large");
      else this.#again(open, "unavailable");
      return;
    }
    this.#at(SESSION_SEND_ANSWER_WAIT_MS, open, () => this.#again(open, "no_acknowledgement"));
  }

  #formed(open: Open, { rights, context }: SendLink): SessionSend | undefined {
    if (open.formed !== undefined && (open.to.kind !== "role" || open.formed.context === context))
      return open.formed.send;
    try {
      const send = open.form(rights);
      const bytes = sizeOf(send.body);
      this.#bytes += bytes - open.bytes;
      open.bytes = bytes;
      open.formed = { send, context };
      return send;
    } catch (error) {
      if (error instanceof SessionSendRefused) this.#refuse(open, error.reason, error.message);
      else {
        this.#options.log("error", `own sends: ${open.id} has no form: ${failureText(error)}`);
        this.#refuse(open, "message");
      }
      return undefined;
    }
  }

  #hear(open: Open, reply: SessionSendReply): void {
    const outcome =
      open.to.kind === "role"
        ? roleSendOutcome(open.formed?.send.publication_id ?? "", reply)
        : agentSendOutcome(reply);
    if (outcome.outcome === "stored") this.#end(open, { id: open.id, ...outcome });
    else {
      if (outcome.outcome === "refused" || outcome.reason === STORED_NOTHING) open.isPosted = false;
      if (outcome.outcome === "again") this.#again(open, outcome.reason, outcome.after_ms);
      else this.#end(open, { id: open.id, ...outcome, ...doubtOf(open) });
    }
  }

  #again(open: Open, reason: string, afterMs = 0): void {
    open.tries += 1;
    open.reason = reason;
    open.notBefore = afterMs > 0 ? this.#options.clock.now() + afterMs : 0;
    this.#keep(open);
    this.#at(sessionSendPauseMs(open.tries, afterMs), open, () => this.#try(open));
  }

  #keep(open: Open): void {
    if (open.later !== undefined) return;
    const { id, reason } = open;
    const later = Promise.withResolvers<SendEnd>();
    open.later = later.resolve;
    this.#options.log("warn", sessionSendLine("kept", id));
    open.answer({ id, outcome: "kept", reason, later: later.promise });
  }

  #refuse(open: Open, reason: SessionSendRefusal, detail?: string): void {
    const { id } = open;
    this.#end(open, {
      id,
      outcome: "refused",
      reason,
      ...(detail === undefined ? {} : { detail }),
      ...doubtOf(open),
    });
  }

  #end(open: Open, end: SendEnd): void {
    if (!this.#open.delete(open.id)) return;
    this.#rest(open);
    this.#bytes -= open.bytes;
    const wasKept = open.later !== undefined;
    if (end.outcome === "stored") {
      if (wasKept) this.#options.log("info", sessionSendLine("stored", end.id));
    } else if (wasKept || end.outcome === "given-up") {
      const known = end.may_be_stored === true ? "may be stored" : "not stored";
      this.#options.log("warn", `Envoy send ${known}: ${end.id} (${end.reason})`);
    }
    (open.later ?? open.answer)(end);
    this.#lookForClose();
  }

  #lookForClose(): void {
    if (this.#closeBy === undefined || this.#open.size > 0) return;
    this.#cancelClose();
    this.#closed.resolve([...this.#givenUp]);
  }

  #at(ms: number, open: Open, run: () => void): void {
    open.cancel();
    open.cancel = this.#options.clock.setTimer(ms, run);
  }

  #rest(open: Open): void {
    open.cancel();
    open.forget();
    open.forget = nothing;
    if (open.isPosted) open.isInDoubt = true;
    open.isPosted = false;
  }
}
