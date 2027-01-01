import {
  type CanonicalScope,
  type HeartbeatRefusal,
  type RoleHolderState,
  type RoleMailCopy,
  type RoleRefuseRequest,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import type { NativeClock } from "../../src/native/clock";
import type { HeartbeatAnswer } from "../../src/native/heartbeat";
import type { RoleAnswer, RoleRequest } from "../../src/native/role";
import { envelopeText } from "./envelope-text";
import { decodeAnswer } from "./role-mail-runs/calls";
import { type Hold, RoleService } from "./role-orders/service";

const LIVE_MS = 300_000;
const GONE_MS = 3_600_000;
const HOP_MS = 10;

export type Verb = RoleRequest["verb"] | "heartbeat" | "end";
export interface Fault {
  readonly request?: "lost" | { readonly lateBy: number };
  readonly answer?:
    | "lost"
    | { readonly lateBy: number }
    | { readonly raw: string }
    | { readonly refusal: HeartbeatRefusal };
}
export interface Caller {
  readonly session: string;
  readonly process: string;
  readonly rights: CanonicalScope;
  readonly connected: () => boolean;
}
interface Asked {
  readonly at: number;
  readonly verb: Verb;
  readonly role: string;
  readonly text: string;
  readonly context: string;
  said?: string;
  saidAt?: number;
}
interface Listener {
  readonly session: string;
  readonly process: string;
  readonly rights: () => CanonicalScope | undefined;
  readonly push: (role: string, epoch: bigint) => void;
}

class Mailbox extends RoleService {
  readonly #state: (session: string, process: string) => RoleHolderState;
  context = "";
  mail: { readonly copy: RoleMailCopy; readonly about: string }[] = [];
  gapAt: number | null = null;

  constructor(state: (session: string, process: string) => RoleHolderState) {
    super();
    this.#state = state;
  }

  override stateOf({ session, process }: Hold): RoleHolderState {
    return this.#state(session, process);
  }
}

export class CaseService {
  readonly asked: Asked[] = [];
  readonly refused: string[] = [];
  readonly reasons: RoleRefuseRequest["reason"][] = [];
  instead: ((verb: Verb) => string | undefined) | undefined;
  isSilentTo: (text: string) => boolean = () => false;
  heartbeatsWait: number | undefined;
  pageSize = 100;
  readonly #clock: NativeClock;
  readonly #roles = new Map<string, Mailbox>();
  readonly #beats = new Map<string, number>();
  readonly #planned = new Map<Verb, Fault[]>();
  readonly #listeners: Listener[] = [];
  #seq = 0n;

  constructor(clock: NativeClock) {
    this.#clock = clock;
  }

  listen(listener: Listener): void {
    this.#listeners.push(listener);
  }

  plan(verb: Verb, ...faults: readonly Fault[]): void {
    this.#planned.set(verb, [...(this.#planned.get(verb) ?? []), ...faults]);
  }

  role(role: string, project = "ACME"): Mailbox {
    const key = `${project}/${role}`;
    let known = this.#roles.get(key);
    if (known === undefined) {
      known = new Mailbox((session, process) => this.#stateOf(session, process));
      known.epoch += BigInt(this.#roles.size) * 1_000_000n;
      this.#roles.set(key, known);
    }
    return known;
  }

  store(
    text: string,
    options: {
      readonly role?: string;
      readonly project?: string;
      readonly about?: string;
      readonly body?: string;
      readonly origin?: string;
      readonly push?: boolean;
    } = {}
  ): void {
    const project = options.project ?? "ACME";
    const name = options.role ?? "reviewer";
    const role = this.role(name, project);
    this.#seq += 1n;
    const digest = this.#seq.toString(16).padStart(64, "0");
    role.mail.push({
      about: options.about ?? project,
      copy: {
        copy: digest,
        seq: this.#seq,
        first_at: this.#clock.now(),
        repeat: false,
        publication_digest: digest,
        origin_subject: options.origin ?? "envoy.roles.v1.send.dispatch.dispatch",
        origin_project: options.about ?? project,
        body: options.body ?? envelopeText(text),
      },
    });
    if (options.push !== false) this.push(name, project);
  }

  push(role: string, project = "ACME", epoch?: bigint): void {
    const { hold, context } = this.role(role, project);
    if (hold === undefined || !this.isLive(hold.session, hold.process)) return;
    for (const listener of this.#listeners) {
      const rights = listener.rights();
      if (
        listener.session !== hold.session ||
        listener.process !== hold.process ||
        rights === undefined
      )
        continue;
      if (tokenAnswerContextId(rights, listener.session) !== context) continue;
      this.#clock.setTimer(HOP_MS, () => listener.push(role, epoch ?? hold.epoch));
    }
  }

  waiting(role = "reviewer", project = "ACME"): number {
    return this.role(role, project).mail.length;
  }

  give(role: string, session: string, process = "other"): Hold {
    const mailbox = this.role(role);
    mailbox.grant(session, process, this.#clock.now());
    this.#beats.set(session + process, Number.POSITIVE_INFINITY);
    return mailbox.hold as Hold;
  }

  loseLeases(): void {
    for (const role of this.#roles.values()) role.loseLeases();
  }

  handBack(role: string): void {
    this.role(role).handBack(this.#clock.now());
  }

  goesAway(session: string, process = "other"): void {
    this.#beats.delete(session + process);
  }

  isLive(session: string, process: string): boolean {
    return this.#stateOf(session, process) === "live";
  }

  #stateOf(session: string, process: string): RoleHolderState {
    const beatAt = this.#beats.get(session + process) ?? Number.NEGATIVE_INFINITY;
    const age = this.#clock.now() - beatAt;
    if (age > GONE_MS) return "gone";
    return age > LIVE_MS ? "unresponsive" : "live";
  }

  beat(session: string, process: string): void {
    this.#beats.set(session + process, this.#clock.now());
  }

  send(caller: Caller, request: RoleRequest, answer: (answer: RoleAnswer) => void): () => void {
    (globalThis as { spin?: (n: string, d?: () => unknown) => void }).spin?.("send", () => ({ who: caller.session, request }));
    const { verb, request: body } = request;
    const words = [
      "mode" in body ? body.mode : undefined,
      "previous_session_id" in body ? `after ${body.previous_session_id}` : undefined,
      "if_epoch" in body ? `seen ${body.if_epoch}` : undefined,
      "holder_epoch" in body ? body.holder_epoch : undefined,
      "after" in body ? `after ${body.after}` : undefined,
      "copy" in body ? `m${BigInt(`0x${body.copy}`)}` : undefined,
      "reason" in body ? body.reason.kind : undefined,
    ];
    return this.#call(
      caller,
      verb,
      body.role,
      [verb, body.role, ...words.filter((word) => word !== undefined)].join(" "),
      () => this.#serve(caller, request),
      (raw) => decodeAnswer(verb, raw),
      answer
    );
  }

  heartbeat(caller: Caller, end: boolean, answer: (answer: HeartbeatAnswer) => void): () => void {
    const verb = end ? "end" : "heartbeat";
    return this.#call<HeartbeatAnswer>(
      caller,
      verb,
      "",
      verb,
      () => {
        if (end) this.#beats.delete(caller.session + caller.process);
        else this.beat(caller.session, caller.process);
        return this.heartbeatsWait === undefined
          ? { result: end ? "ended" : "stands" }
          : { result: "unavailable", retry_after_ms: this.heartbeatsWait };
      },
      (raw) => JSON.parse(raw) as HeartbeatAnswer,
      answer
    );
  }

  #call<T>(
    caller: Caller,
    verb: Verb,
    role: string,
    text: string,
    serve: () => T,
    decode: (raw: string) => T | undefined,
    answer: (value: T) => void
  ): () => void {
    let waiting = true;
    if (caller.connected())
      this.#clock.setTimer(HOP_MS, () => {
        const asked: Asked = {
          at: this.#clock.now(),
          verb,
          role,
          text,
          context: tokenAnswerContextId(caller.rights, caller.session),
        };
        this.asked.push(asked);
        if (this.isSilentTo(text)) return;
        const fault = this.#planned.get(verb)?.shift();
        if (fault?.request === "lost") return;
        const serveAndAnswer = () => {
          const planned = typeof fault?.answer === "object" ? fault.answer : undefined;
          const raw =
            planned !== undefined && "raw" in planned ? planned.raw : this.instead?.(verb);
          const value =
            planned !== undefined && "refusal" in planned
              ? ({
                  result: planned.refusal.code === "unavailable" ? "unavailable" : "refused",
                  ...planned.refusal,
                } as T)
              : raw === undefined
                ? serve()
                : decode(raw);
          if (fault?.answer === "lost") return;
          this.#clock.setTimer(
            planned !== undefined && "lateBy" in planned ? planned.lateBy : 0,
            () => {
              asked.said =
                raw ??
                JSON.stringify(value, (_, value) =>
                  typeof value === "bigint" ? Number(value) : value
                );
              asked.saidAt = this.#clock.now();
              this.#clock.setTimer(HOP_MS, () => {
                if (waiting && caller.connected() && value !== undefined) answer(value);
              });
            }
          );
        };
        if (fault?.request === undefined) serveAndAnswer();
        else this.#clock.setTimer(fault.request.lateBy, serveAndAnswer);
      });
    return () => {
      waiting = false;
    };
  }

  #serve(caller: Caller, request: RoleRequest): RoleAnswer {
    const { verb, request: body } = request;
    const role = this.role(body.role, body.project);
    role.caller = caller;
    const maySee = (project: string) => caller.rights.projects.includes(project);
    const answer = role.answer(request, maySee(body.project), this.#clock.now(), false);
    if (verb === "claim" && answer.result === "held") {
      role.context = tokenAnswerContextId(caller.rights, caller.session);
    }
    if (verb === "catchup" && answer.result === "page") {
      const after = "after" in body ? body.after : 0n;
      const left = role.mail.filter(({ copy }) => copy.seq > after);
      const looked = left.slice(0, this.pageSize);
      return {
        result: "page",
        next: looked.at(-1)?.copy.seq ?? after,
        more: left.length > looked.length,
        gap_at: role.gapAt,
        copies: looked
          .filter(({ about }) => maySee(about))
          .map(({ copy }) => ({
            ...copy,
            repeat: copy.first_at < (role.hold?.at ?? 0),
          })),
      };
    }
    if (answer.result === "done" && (verb === "receipt" || verb === "refuse")) {
      const copy = "copy" in body ? body.copy : "";
      const endsCopy = (stored: (typeof role.mail)[number]) =>
        stored.copy.copy === copy && maySee(body.project) && maySee(stored.about);
      const there = role.mail.some(endsCopy);
      role.mail = role.mail.filter((stored) => !endsCopy(stored));
      if (verb === "refuse" && there && "reason" in body) {
        this.refused.push(body.reason.kind);
        this.reasons.push(body.reason);
      }
    }
    return answer;
  }
}
