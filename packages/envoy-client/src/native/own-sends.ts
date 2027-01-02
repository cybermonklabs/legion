import { NO_PROJECT } from "@legion/contracts";
import {
  agentSend,
  agentSendOutcome,
  type CanonicalScope,
  PROJECT_KEY_MAX_BYTES,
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
  TOKEN_ANSWER_LIMITS,
  teamSend,
} from "@legion/contracts/envoy-native";
import { InvalidArgumentError } from "@nats-io/nats-core";
import type { NativeClock } from "./clock";
import { failureText } from "./mail-log";
import type { FittedPresence } from "./presence";
import { randomToken } from "./reply-inbox";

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
  readonly key?: string;
  readonly subagent?: string;
  readonly roles?: readonly string[];
}

interface Doubt {
  readonly may_be_stored?: true;
}

export interface GivenUpSend extends Doubt {
  readonly id: string;
  readonly outcome: "given-up";
  readonly to: SendTarget;
  readonly reason: string;
}

export type SendEnd =
  | ({ readonly id: string; readonly detail?: string } & Doubt &
      Exclude<SessionSendOutcome, { readonly outcome: "again" }>)
  | GivenUpSend;

export type SendAnswer = { readonly repeat?: true } & (
  | SendEnd
  | {
      readonly id: string;
      readonly outcome: "kept";
      readonly reason: string;
      readonly later: Promise<SendEnd>;
    }
);

export interface SessionSends {
  readonly isAllowed: boolean;
  isRepeat(to: SendTarget, key: string): boolean;
  send(request: SendRequest): Promise<SendAnswer>;
  close(withinMs?: number): Promise<readonly GivenUpSend[]>;
}

export type SendWay = SendTarget["kind"];

export interface SendLink {
  readonly rights: CanonicalScope;
  readonly context: string;
  post(
    way: SendWay,
    word: string,
    send: SessionSend,
    answer: (reply: SessionSendReply) => void
  ): () => void;
}

export interface OwnSendsOptions {
  readonly session: string;
  readonly presence: () => FittedPresence;
  readonly clock: NativeClock;
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly isAllowed: () => boolean;
}

interface Open {
  readonly name: string;
  readonly id: string;
  readonly to: SendTarget;
  readonly form: (rights: CanonicalScope, saidUnder: readonly string[]) => SessionSend;
  readonly first: Promise<SendAnswer>;
  readonly answer: (answer: SendAnswer) => void;
  saidUnder: readonly string[];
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

const ENDS_REMEMBERED = 1_000;
const STORED_NOTHING: string = "stream_full" satisfies SessionSendWait;
const nothing = (): void => {};
const doubtOf = ({ isPosted, isInDoubt }: Open): Doubt =>
  isPosted || isInDoubt ? { may_be_stored: true } : {};
const sizeOf = (text: string): number => new TextEncoder().encode(text).length;
const isOrMayBeStored = (end: SendEnd): boolean =>
  end.outcome === "stored" || end.may_be_stored === true;

function nameOf(to: SendTarget, key: string): string {
  switch (to.kind) {
    case "agent":
      return JSON.stringify([to.kind, to.session, key]);
    case "team":
      return JSON.stringify([to.kind, to.topic, key]);
    case "role":
      return JSON.stringify([to.kind, to.project, to.role, key]);
  }
}

function widestRights(to: SendTarget, saidUnder: readonly string[]): CanonicalScope {
  const project = to.kind === "team" ? NO_PROJECT : to.project;
  const own = saidUnder.length > 0 ? saidUnder : ["A".repeat(PROJECT_KEY_MAX_BYTES)];
  return {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects: project === undefined ? own : project === NO_PROJECT ? [] : [project],
    binding_generation: 0,
    on_behalf_of: "x".repeat(TOKEN_ANSWER_LIMITS.on_behalf_of),
    member: "full",
  };
}

export class OwnSends implements SessionSends {
  readonly #options: OwnSendsOptions;
  readonly #open = new Map<string, Open>();
  readonly #ends = new Map<string, SendEnd>();
  readonly #givenUp: GivenUpSend[] = [];
  readonly #closed = Promise.withResolvers<readonly GivenUpSend[]>();
  #bytes = 0;
  #link: SendLink | undefined;
  #lastProjects: readonly string[] = [];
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

  isRepeat = (to: SendTarget, key: string): boolean => {
    const name = nameOf(to, key);
    return this.#open.has(name) || this.#ends.has(name);
  };

  send = async (asked: SendRequest): Promise<SendAnswer> => {
    const request = structuredClone(asked);
    const { to, key } = request;
    const id = randomToken();
    const name = key === undefined ? id : nameOf(to, key);
    const standing = this.#open.get(name);
    if (standing !== undefined) return { ...(await standing.first), repeat: true };
    const end = this.#ends.get(name);
    if (end !== undefined) {
      this.#remember(name, end);
      return { ...end, repeat: true };
    }
    const refused = (reason: SessionSendRefusal, detail?: string): SendAnswer => ({
      id,
      outcome: "refused",
      reason,
      ...(detail === undefined ? {} : { detail }),
    });
    if (this.#closeBy !== undefined) return refused("closing");
    if (this.#hasNoRights) return refused("not_allowed");
    const form = this.#formOf(id, request);
    const link = this.#link;
    const saidUnder = this.#lastProjects;
    let send: SessionSend;
    try {
      send = form(link?.rights ?? widestRights(to, saidUnder), saidUnder);
    } catch (error) {
      if (error instanceof SessionSendRefused) return refused(error.reason, error.message);
      throw error;
    }
    const bytes = sizeOf(send.body);
    if (!sessionSendFits(this.#open.size, this.#bytes, bytes)) return refused("full");
    const first = Promise.withResolvers<SendAnswer>();
    const open: Open = {
      name,
      id,
      to,
      form,
      first: first.promise,
      answer: first.resolve,
      saidUnder,
      formed: link && { send, context: link.context },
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
    this.#open.set(name, open);
    this.#bytes += bytes;
    if (link === undefined) this.#keep(open);
    else this.#try(open);
    return first.promise;
  };

  close = (withinMs = SESSION_SEND_CLOSE_WAIT_MS): Promise<readonly GivenUpSend[]> => {
    const { clock } = this.#options;
    const within = withinMs < SESSION_SEND_CLOSE_WAIT_MS ? withinMs : SESSION_SEND_CLOSE_WAIT_MS;
    const by = clock.now() + within;
    if (by < (this.#closeBy ?? Number.POSITIVE_INFINITY)) {
      this.#closeBy = by;
      this.#cancelClose();
      this.#cancelClose = clock.setTimer(within, () => this.giveUp());
    }
    this.#lookForClose();
    return this.#closed.promise;
  };

  giveUp(): void {
    for (const open of [...this.#open.values()]) {
      const { id, to, reason } = open;
      const end: GivenUpSend = { id, outcome: "given-up", to, reason, ...doubtOf(open) };
      this.#givenUp.push(end);
      this.#end(open, end);
    }
  }

  connected(link: SendLink): void {
    this.#link = link;
    this.#lastProjects = link.rights.projects;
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

  #remember(name: string, end: SendEnd): void {
    this.#ends.delete(name);
    this.#ends.set(name, end);
    const [oldest] = this.#ends.keys();
    if (oldest !== undefined && this.#ends.size > ENDS_REMEMBERED) this.#ends.delete(oldest);
  }

  #formOf(id: string, { to, said, key, subagent, roles }: SendRequest): Open["form"] {
    const { session, presence, clock } = this.#options;
    const fitted = presence();
    const about = {
      ...("unfit" in fitted
        ? {}
        : {
            machine: fitted.presence.machine_id,
            cwd: fitted.presence.dir,
            title: fitted.presence.title,
          }),
      ...(roles === undefined ? {} : { roles }),
    };
    const names = { id, at: Math.floor(clock.now()), ...(key === undefined ? {} : { key }) };
    return (rights, saidUnder) => {
      const hasAll = saidUnder.every((project) => rights.projects.includes(project));
      const sender = {
        session,
        rights,
        ...(hasAll ? about : {}),
        ...(subagent === undefined ? {} : { subagent }),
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
    const { formed, to, isInDoubt } = open;
    if (formed !== undefined && (formed.context === context || (isInDoubt && to.kind !== "role")))
      return formed.send;
    if (formed === undefined) open.saidUnder = [...open.saidUnder, ...rights.projects];
    try {
      const send = open.form(rights, open.saidUnder);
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
    if (!this.#open.delete(open.name)) return;
    if (open.name !== open.id && isOrMayBeStored(end)) this.#remember(open.name, end);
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
