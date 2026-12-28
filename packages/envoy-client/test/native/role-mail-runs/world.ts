import { isDeepStrictEqual } from "node:util";
import { decodeEnvelope, type Envelope } from "@legion/contracts";
import {
  decodeRoleCatchupAnswer,
  decodeRoleCatchupRequest,
  decodeRoleClaimAnswer,
  decodeRoleClaimRequest,
  decodeRoleLeaseReadRequest,
  decodeRoleReceiptRequest,
  decodeRoleRefuseRequest,
  decodeRoleReleaseRequest,
  encodeRoleCatchupAnswer,
  encodeRoleClaimAnswer,
  encodeRoleEndAnswer,
  encodeRoleLeaseRead,
  type RoleCatchupAnswer,
  type RoleClaimAnswer,
  type RoleClaimMode,
  type RoleLeaseHolder,
  type RoleMailCopy,
  type RoleReleaseMode,
} from "@legion/contracts/envoy-native";
import type { HeartbeatAnswer } from "../../../src/native/heartbeat";
import type { RoleRequest } from "../../../src/native/role";
import { envelopeText } from "../envelope-text";
import type { Fault, Letter, MessageKind, Rights, Run, Runs, Step } from "./data";
import { nameOf } from "./data";
import { Timeline } from "./timeline";

const LETTERS = ["a", "b"] as const;
const FIRST_WAIT_MS = 5_000;
const MOST_OPEN = 16;
const PAUSE_MS = 400;
const LOST_WITHIN_MS = 5_500;
const MOST_CALLS = 2_000;
const SILENT_AFTER_MS = 2 * 60_000;
const ON_ITS_OWN_MS = 1_000;
const RELEASED_WITHIN_MS = 5_000;
const READ_AGAIN_MS = 10_000;
const BEAT_AGAIN_MS = 40_000;
const END_AGAIN_MS = 10_000;
const LONGEST_BEAT_WAIT_MS = 30_000;
const LONGER = 1.25;
const GAP_PUSHES_MS = 5 * 60_000;
const OTHER_SESSION = "01a2a80a-e8ad-7241-9081-1218b905fdad";
const SESSION_BASE = "01a2a80a-e8ad-7241-9081-1218b905fe";
const BEGIN_MS = 1_800_000_000_000;
const MINUTE_MS = 60_000;
const SETTLE_TURNS = 4;
const SETTLES_NOTHING = new Set(["a_later_word", "unavailable", "claim_again"]);

export type Verb = RoleRequest["verb"];
export type Answer = "handled" | "handled before" | "not now" | "never";
export type Told = "held" | "pending" | "lost" | "not allowed" | "newer" | "no answer";

export interface Client {
  claim(role: Letter, byForce: boolean): void;
  release(role: Letter): void;
  handBack(role: Letter): void;
  rights(rights: Rights): void;
  down(): void;
  up(): void;
  push(role: string, epoch: bigint): void;
  stop(withinMs: number | undefined): void;
  crash(): void;
}

export interface Env {
  readonly session: string;
  readonly process: string;
  readonly previous: string | undefined;
  readonly rights: Rights;
  readonly roles: readonly Letter[];
}

export type StartClient = (outside: Outside, env: Env) => Client;

export interface Outside {
  readonly clock: Timeline;
  readonly names: Runs["world"]["roles"];
  call(verb: Verb, rights: Rights, body: string, answer: (raw: string) => void): void;
  heartbeat(end: boolean, answer: (answer: HeartbeatAnswer | undefined) => void): void;
  handle(
    role: Letter,
    copy: RoleMailCopy,
    envelope: Envelope,
    count: number,
    answer: (answer: Answer) => number
  ): boolean;
  gap(role: Letter, at: number, count: number, answer: (answer: Answer) => number): boolean;
  tell(role: Letter, told: Told): void;
}

export interface Outcome {
  readonly broken: readonly string[];
  readonly log: readonly string[];
  readonly host: Record<Letter, readonly string[]>;
  readonly events: number;
}

interface Lease {
  readonly session: string;
  readonly process: string;
  readonly epoch: bigint;
  rights: Rights;
  released: boolean;
  handedBack: boolean;
  at: number;
}

interface Stored {
  readonly name: string;
  readonly kind: MessageKind;
  readonly copy: RoleMailCopy;
  ended: boolean;
  missed: boolean;
}

interface Mood {
  readonly takes: number;
  readonly off: number;
  readonly fails?: boolean;
}

interface HostCall {
  readonly what: string;
  readonly place: number;
  readonly isGap: boolean;
  readonly count: number;
  mood: Mood;
  readonly decide: () => Answer;
  readonly answer: (answer: Answer) => number;
  readonly fault: string;
  readonly begun: number;
  readonly nth: number;
  off: boolean;
  arrived: boolean;
}

interface Went {
  readonly at: number;
  readonly used: number;
  readonly seen: number;
}

interface Sent {
  readonly body: string;
  readonly at: number;
  readonly rights: string;
}

const MOODS: Record<MessageKind, Mood> = {
  plain: { takes: 1_000, off: 0 },
  hidden: { takes: 1_000, off: 0 },
  refused: { takes: 1_000, off: 0 },
  broken: { takes: 1_000, off: 0 },
  newer: { takes: 1_000, off: 0 },
  long: { takes: 40_000, off: 0 },
  put_off: { takes: 1_000, off: 2 },
  off_late: { takes: 6_200, off: 1 },
  fails: { takes: 1_000, off: 2, fails: true },
};

interface RoleState {
  lease: Lease | undefined;
  readonly mail: Stored[];
  gapAt: number;
  wants: boolean;
  forcedAt: number;
  saved: number;
  savedIn: string;
  gaveUpAt: number;
  told: Told | undefined;
  open: HostCall[];
  working: boolean;
  back: number;
  underWay: HostCall[];
  taken: number;
  carried: number;
  lastOffAt: number;
  furthest: number;
  off: HostCall | undefined;
  begun: number;
  holdOpen: Sent | undefined;
  mailOpen: Sent | undefined;
  causes: number;
  asks: number;
  barred: boolean;
  mayClaim: boolean;
  mayLose: boolean;
  noLease: boolean;
  supersededOf: bigint | undefined;
  supersededAt: number;
  claimedAgainAt: number;
  heard: bigint;
  steppedAt: number;
  pushedAt: number;
  newerTold: number;
  lost: boolean;
  asked: RoleClaimMode | undefined;
  handsBack: boolean;
  goes: bigint;
  goesBy: RoleReleaseMode | undefined;
  gone: boolean;
  unsure: boolean;
  mayHear: bigint;
  onWay: number;
  readIn: string;
  readonly due: Map<string, object>;
  readonly unanswered: Set<string>;
  readonly owed: Map<string, number>;
  readonly answers: string[];
}

function newRoleState(): RoleState {
  return {
    lease: undefined,
    mail: [],
    gapAt: 0,
    wants: false,
    forcedAt: Number.NEGATIVE_INFINITY,
    saved: 0,
    savedIn: "",
    gaveUpAt: Number.NEGATIVE_INFINITY,
    told: undefined,
    open: [],
    working: false,
    back: 0,
    underWay: [],
    furthest: 0,
    taken: 0,
    carried: 0,
    lastOffAt: Number.NEGATIVE_INFINITY,
    off: undefined,
    begun: 0,
    holdOpen: undefined,
    mailOpen: undefined,
    causes: 0,
    asks: 0,
    barred: false,
    mayClaim: false,
    mayLose: false,
    noLease: false,
    supersededOf: undefined,
    supersededAt: Number.NEGATIVE_INFINITY,
    claimedAgainAt: Number.NEGATIVE_INFINITY,
    heard: 0n,
    steppedAt: BEGIN_MS,
    pushedAt: Number.NEGATIVE_INFINITY,
    newerTold: 0,
    lost: false,
    asked: undefined,
    handsBack: false,
    goes: 0n,
    goesBy: undefined,
    gone: false,
    unsure: false,
    mayHear: 0n,
    onWay: 0,
    readIn: "",
    due: new Map(),
    unanswered: new Set(),
    owed: new Map(),
    answers: [],
  };
}

const ms = (seconds: number | undefined): number => Math.round((seconds ?? 0) * 1_000);

export async function play(
  runs: Runs,
  run: Run,
  bound: number,
  start: StartClient
): Promise<Outcome> {
  return new World(runs, run, bound, start).play();
}

class World {
  readonly #runs: Runs;
  readonly #run: Run;
  readonly #bound: number;
  readonly #make: StartClient;
  readonly #clock = new Timeline(BEGIN_MS, SETTLE_TURNS);
  readonly #roles: Record<Letter, RoleState> = { a: newRoleState(), b: newRoleState() };
  readonly #log: (() => string)[] = [];
  readonly #broken: string[] = [];

  #client: Client | undefined;
  #out: object | undefined;
  #env: Env | undefined;
  #lastEpoch = 0n;
  #leasesLostUntil = 0;
  #seq = 0n;
  #calls = 0;
  #processes = 0;
  #sessions = 0;
  #stopping = false;
  #ended = false;
  #up = false;
  #connection = 0;
  #rights: Rights = "full";
  #rightsAt = 0;
  #lastFault = 0;
  #over = false;
  #reconnects = 0;
  #beatCause = 0;
  #beats: number[] = [];
  #beaten = false;
  #beatSent = 0;
  #beatOwed = false;
  #beatNotUntil = 0;
  #within: number | undefined;
  #stoppedIn = "";
  #lastBeatAt = Number.NEGATIVE_INFINITY;
  readonly #beatAt = new Map<string, number>();
  readonly #counts = new Map<string, number>();
  readonly #hits = new Set<string>();
  readonly #record = new Map<string, Answer>();
  readonly #asked = new Map<string, number>();
  readonly #brought = new Map<string, RoleMailCopy>();
  #nth = 0;
  readonly #ready = new Set<string>();
  readonly #waits = new Set<string>();
  readonly #untaken = new Set<string>();
  readonly #owedEnds = new Map<string, bigint>();
  readonly #went = new Map<string, Went>();
  readonly #lastSent = new Map<string, number>();
  readonly #notUntil = new Map<string, number>();
  readonly #mayWait = new Map<string, number>();
  readonly #dead = new Set<string>();

  constructor(runs: Runs, run: Run, bound: number, make: StartClient) {
    this.#runs = runs;
    this.#run = run;
    this.#bound = bound;
    this.#make = make;
  }

  async play(): Promise<Outcome> {
    const { world, quiet_for } = this.#runs;
    let last = 0;
    for (const step of this.#run.script.steps) {
      this.#later(ms(step.at), () => this.#step(step));
      const messages = (step.messages?.length ?? 0) * Math.max(step.count ?? 1, 1);
      last = Math.max(last, ms(step.at) + ms(step.for) + messages * ms(step.every));
    }
    this.#every(ms(world.push_again_every), () => {
      for (const l of LETTERS) this.#push(l);
    });
    for (;;) {
      const end = Math.max(BEGIN_MS + last, this.#lastFault) + ms(quiet_for);
      if (this.#clock.now() >= end) break;
      await this.#clock.runUntil(end);
    }
    this.#over = true;
    this.#judgeQuiet();
    this.#client?.crash();
    return {
      broken: this.#broken,
      log: this.#log.map((line) => line()),
      host: { a: this.#roles.a.answers, b: this.#roles.b.answers },
      events: this.#log.length,
    };
  }

  #now(): number {
    return this.#clock.now();
  }

  #later(after: number, run: () => void): void {
    this.#clock.setTimer(after, () => {
      run();
      this.#watch();
    });
  }

  #every(after: number, run: () => void): void {
    this.#later(after, () => {
      if (this.#over) return;
      run();
      this.#every(after, run);
    });
  }

  #say(line: () => string): void {
    const at = ((this.#now() - BEGIN_MS) / 1_000).toFixed(2).padStart(8);
    this.#log.push(() => `${at}  ${line()}`);
  }

  #fail(statement: string, text: string): void {
    const what = `${statement}: ${text}`;
    this.#say(() => `!!!! ${what}`);
    this.#broken.push(what);
  }

  #fault(kind: string, l?: Letter): Fault | undefined {
    const key = l === undefined ? kind : `${kind} ${l}`;
    const n = (this.#counts.get(key) ?? 0) + 1;
    this.#counts.set(key, n);
    if (key === this.#run.stuck) {
      this.#hits.add(key);
      return { name: "request_lost", on: [] };
    }
    const call = `${key} ${n}`;
    for (const at of this.#run.faults) {
      if (at.call === call) this.#hits.add(call);
      const space = at.call.lastIndexOf(" ");
      const first = Number(at.call.slice(space + 1));
      if (at.call.slice(0, space) !== key || n < first || n >= first + (at.fault.times ?? 1)) {
        continue;
      }
      this.#faultAt(this.#now() + ms(at.fault.after));
      this.#say(() => `     fault: ${at.fault.name}`);
      return at.fault;
    }
    return undefined;
  }

  #faultAt(at: number): void {
    this.#lastFault = Math.max(this.#lastFault, at);
  }

  #sees(rights: Rights, l: Letter, stored?: Stored): boolean {
    return rights !== "narrow" || (l !== "b" && stored?.kind !== "hidden");
  }

  #underRights(): string {
    return `${this.#rights}${this.#rightsAt}`;
  }

  #inConnection(): string {
    return `${this.#processes}.${this.#sessions}.${this.#reconnects}`;
  }

  #outside(env: Env): Outside {
    const token = {};
    this.#out = token;
    this.#env = env;
    const lives = () => this.#out === token;
    return {
      clock: this.#clock,
      names: this.#runs.world.roles,
      call: (verb, rights, body, answer) => {
        if (lives()) this.#call(lives, env, verb, rights, body, answer);
      },
      heartbeat: (end, answer) => {
        if (lives()) this.#heartbeat(lives, env, end, answer);
      },
      handle: (l, copy, envelope, count, answer) =>
        !lives() || this.#handle(lives, l, copy, envelope, count, answer),
      gap: (l, at, count, answer) => !lives() || this.#gap(lives, env, l, at, count, answer),
      tell: (l, told) => {
        if (lives()) this.#tell(lives, l, told);
      },
    };
  }

  #call(
    lives: () => boolean,
    env: Env,
    verb: Verb,
    rights: Rights,
    body: string,
    answer: (raw: string) => void
  ): void {
    const { l, epoch, copy } = this.#readCall(verb, body);
    this.#calls += 1;
    if (this.#calls >= MOST_CALLS) {
      if (this.#calls === MOST_CALLS) {
        this.#fail("no spin", `${MOST_CALLS} calls go out in one run`);
      }
      return;
    }
    const role = this.#roles[l];
    this.#say(() => `${verb} ${l} ${body.replace(/^.*?"project":"\w+",?/, "")}`);
    const fault = this.#fault(verb, l);
    this.#judgeCall(verb, l, epoch, copy, body);
    const sentAt = this.#now();
    const call = verb + copy;
    role.unanswered.add(call);
    if (!role.owed.has(call)) role.owed.set(call, sentAt);
    this.#lastSent.set(l + call, sentAt);
    if (!this.#up) return;
    const connection = this.#connection;
    const under = this.#underRights();
    const { world } = this.#runs;
    const half = ms(world.answer_after) / 2;
    const slow = ms(world.slow[`${verb} ${l}`]);
    const reply = (raw: string, after: number) =>
      this.#later(after, () => {
        if (!lives() || connection !== this.#connection || !this.#up) return;
        const newest = this.#lastSent.get(l + call) === sentAt;
        if (newest && fault?.name !== "answer_unreadable") role.unanswered.delete(call);
        this.#judgeAnswer(verb, l, under, epoch, copy, body, raw, newest);
        answer(raw);
      });
    const serve = (after: number, then: (raw: string) => void) =>
      this.#later(after, () =>
        then(this.#serve(verb, l, env, rights, body, fault?.name === "page_misses_one"))
      );
    const nothing = () => {};
    const answered = (raw: string) => reply(raw, half + slow);
    switch (fault?.name) {
      case "request_lost":
        break;
      case "request_late":
        serve(ms(fault.after), answered);
        break;
      case "request_twice":
        serve(half, answered);
        serve(half + 1_000, nothing);
        break;
      case "answer_lost":
        serve(half, nothing);
        break;
      case "answer_late":
        serve(half, (raw) => reply(raw, ms(fault.after) + slow));
        break;
      case "answer_unreadable":
        serve(half, () => reply(unreadable(verb, body), half + slow));
        break;
      case "answer_unavailable":
        reply(unavailable(verb, ms(fault.after)), 2 * half + slow);
        break;
      case "host_lets_go":
      case "host_hands_back":
        serve(half, (raw) => {
          answered(raw);
          const step = fault.name === "host_lets_go" ? "host_release" : "host_hand_back";
          if (role.wants) this.#step({ at: 0, do: step, role: l });
        });
        break;
      case "connection_breaks":
        serve(half, nothing);
        this.#later(half, () => this.#breakConnection());
        break;
      default:
        serve(half, answered);
    }
  }

  #letter(name: { readonly role: string; readonly project: string }): Letter {
    const { roles } = this.#runs.world;
    const l = LETTERS.find((x) => roles[x].role === name.role && roles[x].project === name.project);
    if (l === undefined) throw new Error(`no role ${name.role} of ${name.project}`);
    return l;
  }

  #readCall(verb: Verb, body: string): { l: Letter; epoch: bigint; copy: string } {
    switch (verb) {
      case "claim":
        return { l: this.#letter(decodeRoleClaimRequest(body)), epoch: 0n, copy: "" };
      case "read": {
        const request = decodeRoleLeaseReadRequest(body);
        if (request === undefined) throw new Error(`cannot read ${body}`);
        return { l: this.#letter(request), epoch: 0n, copy: "" };
      }
      case "catchup": {
        const request = decodeRoleCatchupRequest(body);
        return { l: this.#letter(request), epoch: request.holder_epoch, copy: "" };
      }
      case "release": {
        const request = decodeRoleReleaseRequest(body);
        return { l: this.#letter(request), epoch: request.holder_epoch, copy: "" };
      }
      case "receipt":
      case "refuse": {
        const request =
          verb === "receipt" ? decodeRoleReceiptRequest(body) : decodeRoleRefuseRequest(body);
        return { l: this.#letter(request), epoch: request.holder_epoch, copy: request.copy };
      }
    }
  }

  #breakConnection(): void {
    if (!this.#up) return;
    this.#say(() => "== the connection breaks");
    this.#up = false;
    this.#connection += 1;
    this.#forgetOpen();
    const out = this.#out;
    this.#client?.down();
    this.#later(ms(this.#runs.world.reconnect_after), () => {
      if (out !== this.#out || this.#up) return;
      this.#say(() => "== it is up again");
      this.#up = true;
      this.#beaten = false;
      this.#allMove();
      this.#client?.up();
    });
  }

  #forgetOpen(): void {
    for (const l of LETTERS) {
      this.#roles[l].holdOpen = undefined;
      this.#roles[l].mailOpen = undefined;
    }
    this.#brought.clear();
  }

  #push(l: Letter): void {
    const role = this.#roles[l];
    const { lease } = role;
    if (lease === undefined || lease.released || lease.session === OTHER_SESSION) return;
    const gap = this.#now() - role.gapAt < GAP_PUSHES_MS;
    const waits = role.mail.some((m) => !m.ended && this.#sees(lease.rights, l, m));
    if (!gap && !waits) return;
    const fault = this.#fault("push", l);
    const { epoch, rights } = lease;
    const connection = this.#connection;
    const client = this.#client;
    this.#later(ms(this.#runs.world.answer_after) / 2, () => {
      if (fault?.name === "push_lost" || !this.#up || connection !== this.#connection) return;
      if (rights !== this.#rights || client !== this.#client) return;
      this.#say(() => `push ${l}`);
      role.pushedAt = this.#now();
      this.#moves(l);
      client?.push(this.#runs.world.roles[l].role, epoch);
    });
  }

  #lives({ session, process }: Lease): boolean {
    if (session === OTHER_SESSION) return true;
    const at = this.#beatAt.get(session + process);
    return at !== undefined && this.#now() - at <= ms(this.#runs.world.live_for);
  }

  #nextEpoch(): bigint {
    const now = BigInt(this.#now()) * 1_000n;
    this.#lastEpoch = now > this.#lastEpoch ? now : this.#lastEpoch + 1n;
    return this.#lastEpoch;
  }

  #serve(verb: Verb, l: Letter, env: Env, rights: Rights, body: string, missOne: boolean): string {
    const role = this.#roles[l];
    const { lease } = role;
    const now = this.#now();
    const sees = this.#sees(rights, l);
    const holderOf = (x: Lease): RoleLeaseHolder => ({
      session: x.session,
      client_instance_id: x.process,
      holder_state: this.#lives(x) ? "live" : "gone",
      last_seen: null,
      handed_back: x.handedBack,
    });
    switch (verb) {
      case "claim": {
        const answer = this.#claim(l, env, rights, body, holderOf);
        this.#say(() => `     claim ${l}: ${answer.result}`);
        return encodeRoleClaimAnswer(answer);
      }
      case "read":
        if (!sees && (lease === undefined || lease.released || lease.session !== env.session)) {
          return encodeRoleLeaseRead({ result: "not_allowed" });
        }
        if (lease === undefined) return encodeRoleLeaseRead({ result: "no_lease" });
        return encodeRoleLeaseRead({
          result: "lease",
          holder: lease.released ? null : holderOf(lease),
          holder_epoch: lease.epoch,
        });
      case "catchup": {
        const request = decodeRoleCatchupRequest(body);
        const mine = isMine(lease, env, request.holder_epoch);
        return encodeRoleCatchupAnswer(
          this.#page(l, rights, request.after, lease, mine, sees, missOne)
        );
      }
      case "release": {
        const request = decodeRoleReleaseRequest(body);
        if (lease === undefined) return encodeRoleEndAnswer({ result: "claim_again" });
        if (!isMine(lease, env, request.holder_epoch)) {
          return encodeRoleEndAnswer({ result: "superseded" });
        }
        if (request.mode === "hand_back") {
          lease.handedBack = true;
          lease.at = now;
        } else lease.released = true;
        return encodeRoleEndAnswer({ result: "done" });
      }
      case "receipt":
      case "refuse": {
        const request =
          verb === "receipt" ? decodeRoleReceiptRequest(body) : decodeRoleRefuseRequest(body);
        if (lease === undefined) return encodeRoleEndAnswer({ result: "claim_again" });
        if (!isMine(lease, env, request.holder_epoch)) {
          return encodeRoleEndAnswer({ result: "superseded" });
        }
        const stored = role.mail.find((m) => m.copy.copy === request.copy);
        if (stored !== undefined && !stored.ended && this.#sees(rights, l, stored)) {
          stored.ended = true;
          this.#say(() => `     ${stored.name} ends by a ${verb}`);
          this.#judgeEnd(verb, stored);
        }
        return encodeRoleEndAnswer({ result: "done" });
      }
    }
  }

  #claim(
    l: Letter,
    env: Env,
    rights: Rights,
    body: string,
    holderOf: (lease: Lease) => RoleLeaseHolder
  ): RoleClaimAnswer {
    const role = this.#roles[l];
    const { lease } = role;
    const now = this.#now();
    const request = decodeRoleClaimRequest(body);
    if (!this.#sees(rights, l)) return { result: "refused", reason: "not_allowed" };
    const free =
      lease === undefined ||
      lease.released ||
      (lease.handedBack && now - lease.at > ms(this.#runs.world.live_for));
    if (!free) {
      const same = lease.process === env.process && lease.session === env.session;
      const last = lease.process === env.process && lease.session === request.previous_session_id;
      if (same && !lease.handedBack) {
        lease.rights = rights;
        return { result: "held", holder_epoch: lease.epoch };
      }
      const byForce =
        request.mode === "hard" &&
        (request.if_epoch === undefined || request.if_epoch === lease.epoch);
      if (!same && !last && this.#lives(lease) && !byForce) {
        return { result: "refused", reason: "held_by_other", holder: holderOf(lease) };
      }
      if (
        lease.session === OTHER_SESSION &&
        request.if_epoch === undefined &&
        lease.at > role.forcedAt
      ) {
        this.#fail(
          "epoch",
          `a repeated claim by force takes role ${l} from a holder that came after the host's word`
        );
      }
    }
    const epoch = this.#nextEpoch();
    role.lease =
      now < this.#leasesLostUntil
        ? undefined
        : {
            session: env.session,
            process: env.process,
            epoch,
            rights,
            released: false,
            handedBack: false,
            at: now,
          };
    return { result: "held", holder_epoch: epoch };
  }

  #page(
    l: Letter,
    rights: Rights,
    after: bigint,
    lease: Lease | undefined,
    mine: boolean,
    sees: boolean,
    missOne: boolean
  ): RoleCatchupAnswer {
    if (!sees) return { result: "not_allowed" };
    if (lease === undefined) return { result: "claim_again" };
    if (!mine) return { result: "superseded" };
    const role = this.#roles[l];
    const copies: RoleMailCopy[] = [];
    let next = after;
    let more = false;
    let looked = 0;
    let misses = missOne;
    for (const m of role.mail) {
      if (m.ended || m.copy.seq <= after) continue;
      if (looked === this.#runs.world.page_looks_at) {
        more = true;
        break;
      }
      looked += 1;
      next = m.copy.seq;
      if (!this.#sees(rights, l, m)) continue;
      if (misses) {
        misses = false;
        m.missed = true;
        continue;
      }
      copies.push({ ...m.copy, repeat: m.copy.first_at < lease.at });
    }
    return { result: "page", next, more, gap_at: role.gapAt === 0 ? null : role.gapAt, copies };
  }

  #store(l: Letter, kind: MessageKind): void {
    const { mail } = this.#roles[l];
    this.#seq += 1n;
    const name = `${l}${mail.length + 1}`;
    const text = envelopeText(name);
    const body =
      kind === "broken"
        ? text.slice(0, -1)
        : kind === "newer"
          ? `{"format":2,${text.slice(1)}`
          : text;
    const digest = this.#seq.toString(16).padStart(64, "0");
    mail.push({
      name,
      kind,
      ended: false,
      missed: false,
      copy: {
        copy: digest,
        seq: this.#seq,
        first_at: this.#now(),
        repeat: false,
        publication_digest: digest,
        origin_subject: "envoy.roles.v1.send.session.ses_a.c",
        origin_project: this.#runs.world.roles[l].project,
        body,
      },
    });
    this.#say(() => `${name} is stored (${kind})`);
  }

  #handle(
    lives: () => boolean,
    l: Letter,
    copy: RoleMailCopy,
    envelope: Envelope,
    count: number,
    answer: (answer: Answer) => number
  ): boolean {
    const m = this.#roles[l].mail.find((x) => x.copy.copy === copy.copy);
    if (m === undefined) {
      this.#fail("order", `the host gets a message that role ${l} never had`);
      return true;
    }
    this.#say(() => `host gets ${m.name} with ${count}`);
    this.#judgeHandle(l, m, copy, envelope);
    return this.#host(lives, l, {
      what: m.name,
      place: 2 * Number(copy.seq),
      isGap: false,
      count,
      answer,
      mood: MOODS[m.kind],
      decide: () => {
        if (this.#record.get(m.name) === "handled") return "handled before";
        if (m.kind === "refused") {
          this.#record.set(m.name, "never");
          return "never";
        }
        this.#judgeShown(l, m);
        this.#record.set(m.name, "handled");
        return "handled";
      },
    });
  }

  #gap(
    lives: () => boolean,
    env: Env,
    l: Letter,
    at: number,
    count: number,
    answer: (answer: Answer) => number
  ): boolean {
    const role = this.#roles[l];
    this.#say(() => `host gets a gap of ${l} with ${count}`);
    this.#judgeGap(l, at);
    return this.#host(lives, l, {
      what: `gap ${l} ${at}`,
      place: 2 * role.furthest + 1,
      isGap: true,
      count,
      answer,
      mood: { takes: 1_000, off: 1 },
      decide: () => {
        role.saved = Math.max(role.saved, at);
        role.savedIn = env.process;
        return "handled";
      },
    });
  }

  #host(
    lives: () => boolean,
    l: Letter,
    given: Pick<HostCall, "what" | "place" | "isGap" | "count" | "answer" | "mood" | "decide">
  ): boolean {
    const role = this.#roles[l];
    const fault = this.#fault("host", l)?.name ?? "";
    this.#nth += 1;
    const call: HostCall = {
      ...given,
      fault,
      begun: role.begun,
      nth: this.#nth,
      off: false,
      arrived: false,
    };
    if (role.open.length >= MOST_OPEN) {
      this.#fail("the limits", `${role.open.length + 1} calls of role ${l} are with the host`);
    }
    this.#judgeStart(l, call);
    role.furthest = Math.max(role.furthest, Math.floor(call.place / 2));
    if (fault === "host_not_given") {
      this.#say(() => `the host does not get ${call.what}`);
      this.#judgeTaken(l, call, "not now");
      return false;
    }
    if (fault === "host_fails") {
      call.mood = { takes: 1_000, off: (this.#asked.get(call.what) ?? 0) + 1, fails: true };
    }
    role.open.push(call);
    this.#later(ms(this.#runs.world.arrives_after[l]), () => {
      if (lives() && role.open.includes(call)) this.#arrives(lives, l, call);
    });
    return true;
  }

  #arrives(lives: () => boolean, l: Letter, call: HostCall): void {
    const role = this.#roles[l];
    call.arrived = true;
    if (call.count < role.back) this.#later(0, () => this.#putOff(lives, l, [call]));
    else if (this.#fails(call)) {
      this.#later(call.mood.takes, () => {
        if (!lives()) return;
        if (this.#isOpen(l, call.what)) {
          this.#asked.set(call.what, (this.#asked.get(call.what) ?? 0) + 1);
        }
        this.#putOff(lives, l, [call, ...this.#behind(l, call)]);
      });
    } else this.#work(lives, l);
  }

  #behind(l: Letter, call: HostCall): HostCall[] {
    return this.#roles[l].open.filter((x) => x.arrived && x.place > call.place);
  }

  #row(l: Letter): HostCall[] {
    const { open, underWay } = this.#roles[l];
    const row = open
      .filter((call) => call.arrived && !underWay.some((x) => x.place < call.place))
      .sort((x, y) => x.place - y.place);
    const failing = row.findIndex((call) => this.#fails(call));
    return failing === -1 ? row : row.slice(0, failing);
  }

  #fails({ what, mood }: HostCall): boolean {
    const isOff = (this.#asked.get(what) ?? 0) < mood.off;
    return mood.fails === true && isOff && !this.#record.has(what);
  }

  #work(lives: () => boolean, l: Letter): void {
    const role = this.#roles[l];
    const first = this.#row(l)[0];
    if (role.working || first === undefined) return;
    role.working = true;
    if (this.#run.stuck === `host ${l}`) return;
    this.#later(first.mood.takes, () => {
      if (!lives()) return;
      role.working = false;
      const row = this.#row(l);
      let off = false;
      for (const call of row) {
        const asked = this.#asked.get(call.what) ?? 0;
        if (!off && asked < call.mood.off && !this.#record.has(call.what)) {
          this.#asked.set(call.what, asked + 1);
          off = true;
        }
        call.off = off;
      }
      this.#answers(lives, l, row);
    });
  }

  #putOff(lives: () => boolean, l: Letter, calls: readonly HostCall[]): void {
    if (!lives()) return;
    const open = calls.filter((call) => this.#roles[l].open.includes(call));
    for (const call of open) call.off = true;
    this.#answers(lives, l, open);
  }

  #answers(lives: () => boolean, l: Letter, calls: readonly HostCall[]): void {
    const role = this.#roles[l];
    for (const call of calls) {
      if (call.fault === "crash_before_record") {
        this.#crash();
        return;
      }
      const isGap = call.what.startsWith("gap");
      let word: Answer = "not now";
      if (!call.off) word = call.decide();
      else if (!this.#record.has(call.what) && !isGap) {
        this.#waits.add(call.what);
        this.#untaken.add(call.what);
      }
      this.#say(() => `host answers ${call.what}: ${word}`);
      role.answers.push(`${isGap ? "gap" : call.what} ${word}`);
      if (call.fault === "crash_after_record") {
        this.#crash();
        return;
      }
      role.open = role.open.filter((x) => x !== call);
      role.onWay += 1;
      if (word === "not now") role.underWay.push(call);
      this.#later(ms(this.#runs.world.taken_in_after[l]), () => {
        if (!lives()) return;
        role.onWay -= 1;
        this.#judgeTaken(l, call, word);
        const count = call.answer(word);
        role.underWay = role.underWay.filter((x) => x !== call);
        if (!lives() || word !== "not now") return;
        if (count !== role.taken) {
          this.#fail(
            "the number",
            `the library gives ${count} back for ${call.what}, and it has taken in ${role.taken}`
          );
        }
        role.back = count;
        this.#putOff(
          lives,
          l,
          this.#behind(l, call).filter((x) => x.count < count)
        );
      });
    }
    this.#work(lives, l);
  }

  #tell(lives: () => boolean, l: Letter, told: Told): void {
    const role = this.#roles[l];
    this.#say(() => `host is told: ${l} ${told}`);
    if (told === "newer") {
      role.newerTold += 1;
      const newer = role.mail.filter(({ kind }) => kind === "newer").length;
      if (role.newerTold > newer) {
        this.#fail(
          "only what it has to hear",
          `the host is told ${role.newerTold} times of newer messages of role ${l}, and there are ${newer}`
        );
      }
      return;
    }
    if (told === "no answer") {
      const since = Math.min(role.steppedAt, ...role.owed.values());
      const waited = role.owed.size === 0 ? 0 : this.#now() - since;
      if (waited < SILENT_AFTER_MS) {
        this.#fail(
          "only what it has to hear",
          `the host is told that role ${l} has no answer, and it has waited for ${waited} ms`
        );
      }
      return;
    }
    this.#judgeTold(l, told);
    if (told !== "held") {
      const row = role.open.filter(({ arrived }) => arrived);
      this.#later(0, () => this.#putOff(lives, l, row));
    }
    role.told = told;
    role.lost = told === "lost";
  }

  #crash(): void {
    this.#say(() => "== the process ends");
    this.#faultAt(this.#now());
    this.#halt();
    this.#later(ms(this.#runs.world.restart_after), () => {
      if (this.#out === undefined && !this.#stopping) this.#start(undefined);
    });
  }

  #halt(): void {
    if (this.#out === undefined) return;
    const client = this.#client;
    this.#out = undefined;
    this.#up = false;
    this.#connection += 1;
    this.#forget();
    this.#later(0, () => client?.crash());
  }

  #heartbeat(
    lives: () => boolean,
    env: Env,
    end: boolean,
    answer: (answer: HeartbeatAnswer | undefined) => void
  ): void {
    const kind = end ? "end" : "heartbeat";
    this.#say(() => kind);
    const fault = this.#fault(kind);
    this.#judgeBeat(end);
    if (!this.#up) return;
    const connection = this.#connection;
    const under = this.#reconnects;
    const half = ms(this.#runs.world.answer_after) / 2;
    const key = env.session + env.process;
    const serve = (after: number) =>
      this.#later(after, () => {
        if (end) this.#beatAt.delete(key);
        else this.#beatAt.set(key, this.#now());
      });
    const reply = (word: HeartbeatAnswer | undefined, after: number) =>
      this.#later(after, () => {
        if (!lives() || connection !== this.#connection || !this.#up) return;
        this.#say(() => `     ${kind}: ${word?.result ?? "unreadable"}`);
        if (word !== undefined && word.result !== "unavailable") this.#beatOwed = false;
        if (word?.result === "unavailable" && !end && under === this.#reconnects) {
          this.#beatNotUntil = this.#now() + Math.min(word.retry_after_ms, LONGEST_BEAT_WAIT_MS);
        }
        answer(word);
      });
    const good = { result: end ? "ended" : "stands" } as const;
    switch (fault?.name) {
      case "request_lost":
        break;
      case "request_late":
        serve(ms(fault.after));
        break;
      case "answer_lost":
        serve(half);
        break;
      case "answer_late":
        serve(half);
        reply(good, ms(fault.after));
        break;
      case "answer_unreadable":
        serve(half);
        reply(undefined, 2 * half);
        break;
      case "answer_unavailable":
        reply({ result: "unavailable", retry_after_ms: ms(fault.after) }, 2 * half);
        break;
      case "answer_refused":
        reply({ result: "refused", code: "bad_request" }, 2 * half);
        break;
      case "connection_breaks":
        serve(half);
        this.#later(half, () => this.#breakConnection());
        break;
      default:
        serve(half);
        reply(good, 2 * half);
    }
  }

  #forget(): void {
    for (const l of LETTERS) {
      const fresh = newRoleState();
      const role = this.#roles[l];
      Object.assign(role, {
        told: undefined,
        open: [],
        working: false,
        back: 0,
        underWay: [],
        taken: 0,
        carried: 0,
        lastOffAt: fresh.lastOffAt,
        off: undefined,
        holdOpen: undefined,
        mailOpen: undefined,
        barred: false,
        mayClaim: false,
        mayLose: false,
        noLease: false,
        supersededOf: undefined,
        supersededAt: fresh.supersededAt,
        claimedAgainAt: fresh.claimedAgainAt,
        heard: 0n,
        steppedAt: this.#now(),
        pushedAt: fresh.pushedAt,
        newerTold: 0,
        lost: false,
        asked: undefined,
        goes: 0n,
        goesBy: undefined,
        gone: false,
        unsure: false,
        mayHear: 0n,
        onWay: 0,
      });
      role.due.clear();
      role.unanswered.clear();
      role.owed.clear();
    }
    for (const set of [
      this.#waits,
      this.#untaken,
      this.#brought,
      this.#ready,
      this.#owedEnds,
      this.#went,
      this.#lastSent,
      this.#notUntil,
      this.#mayWait,
      this.#dead,
    ]) {
      set.clear();
    }
  }

  #session(): string {
    return SESSION_BASE + this.#sessions.toString(16).padStart(2, "0");
  }

  #start(previous: string | undefined): void {
    this.#halt();
    if (previous === undefined) this.#processes += 1;
    else this.#sessions += 1;
    const env: Env = {
      session: this.#session(),
      process: `process-${this.#processes}`,
      previous,
      rights: this.#rights,
      roles: LETTERS.filter((l) => this.#roles[l].wants),
    };
    this.#up = true;
    this.#stopping = false;
    this.#ended = false;
    this.#within = undefined;
    this.#beaten = false;
    this.#beatNotUntil = 0;
    this.#say(() => `== ${env.process} starts in session ${env.session.slice(-2)}`);
    this.#client = this.#make(this.#outside(env), env);
  }

  #step(step: Step): void {
    const { role: l } = step;
    if (step.do === "start") {
      if (this.#processes === 0) for (const x of LETTERS) this.#roles[x].wants = true;
      this.#start(undefined);
      return;
    }
    if (step.do === "new_session") {
      if (this.#out !== undefined) this.#start(this.#session());
      return;
    }
    const client = this.#out === undefined ? undefined : this.#client;
    const now = this.#now();
    this.#say(() => `== ${step.do} ${l ?? ""} ${step.rights ?? ""}`);
    if (l === undefined) this.#stepOfAll(step, client, now);
    else this.#stepOfRole(step, l, client, now);
  }

  #stepOfAll(step: Step, client: Client | undefined, now: number): void {
    switch (step.do) {
      case "lose_leases":
        for (const l of LETTERS) this.#roles[l].lease = undefined;
        this.#leasesLostUntil = now + ms(step.for);
        return;
      case "stop":
        this.#stopping = true;
        this.#stoppedIn = this.#inConnection();
        if (step.within !== undefined) {
          this.#within = ms(step.within);
          this.#isGoneAfter(this.#within);
        }
        client?.stop(step.within === undefined ? undefined : ms(step.within));
        return;
      case "crash":
        this.#crash();
        return;
      case "break":
        this.#breakConnection();
        return;
      case "rights":
        this.#rights = step.rights ?? "full";
        this.#rightsAt = now;
        this.#up = client !== undefined;
        this.#beaten = false;
        this.#allMove();
        for (const l of LETTERS) this.#roles[l].barred = false;
        this.#forgetOpen();
        client?.rights(this.#rights);
        return;
      case "end_own":
        this.#beatAt.delete(`${this.#session()}other process`);
        return;
      default:
        throw new Error(`no such step: ${step.do}`);
    }
  }

  #stepOfRole(step: Step, l: Letter, client: Client | undefined, now: number): void {
    const role = this.#roles[l];
    const { lease } = role;
    switch (step.do) {
      case "store": {
        const kinds = Array.from({ length: step.count ?? 1 }, () => step.messages ?? []).flat();
        const every = ms(step.every);
        for (const [i, kind] of kinds.entries()) {
          if (every === 0) this.#store(l, kind);
          else {
            this.#later(i * every, () => {
              this.#store(l, kind);
              this.#push(l);
            });
          }
        }
        if (every === 0) for (const _ of kinds) this.#push(l);
        return;
      }
      case "gap":
        role.gapAt = now;
        return;
      case "take": {
        const other = this.#otherLease(OTHER_SESSION, "other", now);
        role.lease = other;
        this.#later(1_000, () => {
          if (role.lease !== other || other.released) return;
          for (const m of role.mail) if (isGiven(m)) m.ended = true;
        });
        return;
      }
      case "take_own":
        this.#beatAt.set(`${this.#session()}other process`, now);
        role.lease = this.#otherLease(this.#session(), "other process", now);
        return;
      case "open":
        if (
          this.#run.faults.length === 0 &&
          this.#run.stuck === undefined &&
          role.open.length !== step.count
        ) {
          this.#fail(
            "the limits",
            `the host has ${role.open.length} calls of role ${l} open, and not ${step.count}`
          );
        }
        return;
      case "let_go":
        if (lease?.session === OTHER_SESSION) lease.released = true;
        return;
      case "host_claim":
        this.#moves(l);
        role.asks += 1;
        role.barred = false;
        role.asked = step.by_force ? "hard" : "soft";
        role.wants = true;
        if (step.by_force) role.forcedAt = now;
        client?.claim(l, step.by_force ?? false);
        return;
      case "host_release":
        this.#moves(l);
        role.handsBack = false;
        role.gone = false;
        role.wants = false;
        role.gaveUpAt = now;
        role.told = undefined;
        client?.release(l);
        return;
      case "host_hand_back":
        this.#moves(l);
        role.asks += 1;
        role.barred = false;
        role.handsBack = true;
        role.gone = false;
        role.wants = false;
        role.gaveUpAt = now;
        role.told = undefined;
        client?.handBack(l);
        return;
      default:
        throw new Error(`no such step: ${step.do}`);
    }
  }

  #isGoneAfter(within: number): void {
    const out = this.#out;
    const connection = this.#up ? this.#inConnection() : undefined;
    const sent = this.#beatSent;
    this.#later(within, () => {
      if (out !== this.#out) return;
      const stands = this.#up && connection === this.#inConnection();
      if (stands && !this.#ended) {
        this.#fail("the end", `the program is gone after ${within} ms, and no end went out`);
      } else if (stands && this.#beatOwed && this.#beatSent === sent + 1) {
        this.#fail(
          "heartbeat again",
          `the program is gone after ${within} ms, and its end had no answer and went once`
        );
      }
      this.#say(() => "== the program is gone");
      this.#halt();
    });
  }

  #otherLease(session: string, process: string, at: number): Lease {
    const epoch = this.#nextEpoch();
    return { session, process, epoch, rights: "full", released: false, handedBack: false, at };
  }

  #judgeCall(verb: Verb, l: Letter, epoch: bigint, copy: string, body: string): void {
    const role = this.#roles[l];
    const now = this.#now();
    const repeats = role.unanswered.has(verb + copy);
    const m = copy === "" ? undefined : role.mail.find((x) => x.copy.copy === copy);
    if (epoch !== 0n && epoch === role.mayHear) this.#hears(l, epoch);
    if (m !== undefined) {
      this.#owedEnds.set(m.name, epoch);
    }
    if (epoch !== 0n && this.#dead.has(l + epoch)) {
      this.#fail("epoch", `a ${verb} of ${l} goes out for an epoch that was answered superseded`);
    }
    if (this.#ended) this.#fail("the end", `a ${verb} of ${l} goes out after the last heartbeat`);
    const left = this.#leftOpen(l);
    const since = now - role.gaveUpAt;
    const mustWait = epoch === role.heard && !role.barred && !role.noLease;
    if (verb === "release" && left !== "" && since < this.#bound && mustWait) {
      this.#fail("the end", `role ${l} is released ${since} ms after its end, and ${left} is open`);
    }
    if (this.#stopping && verb === "release" && role.wants) {
      this.#fail("the end", `role ${l} is released at the program's end`);
    }
    if (verb === "release") this.#judgeRelease(l, epoch, body, repeats);
    if (verb === "claim" && role.lost && role.asked === undefined && !repeats) {
      this.#fail("epoch", `a claim of ${l} goes out after the word lost, and the host did not ask`);
    }
    if (verb === "claim" && !this.#beaten) {
      this.#fail("heartbeat first", `a claim of ${l} goes out before its connection's heartbeat`);
    }
    const sent = { at: now, rights: this.#underRights() };
    if (asksWho(verb)) {
      const { holdOpen } = role;
      if (holdOpen !== undefined && now - holdOpen.at < FIRST_WAIT_MS) {
        this.#fail(
          "one at a time",
          `a ${verb} of ${l} goes out while a ${holdOpen.body} has no answer`
        );
      }
      if (this.#up) role.holdOpen = { ...sent, body: verb };
    }
    if (verb === "catchup") {
      const { mailOpen } = role;
      const mark = String(epoch);
      if (mailOpen?.body === mark && now - mailOpen.at < FIRST_WAIT_MS) {
        this.#fail("one at a time", `a second read of ${l}'s mail goes out while one is open`);
      }
      if (this.#up) role.mailOpen = { ...sent, body: mark };
      if (decodeRoleCatchupRequest(body).after === 0n) {
        role.readIn = this.#inConnection();
        this.#readsAnew(l);
      }
    }
    const until = this.#notUntil.get(verb + l + copy) ?? 0;
    if (now < until) {
      this.#fail("no spin", `a ${verb} of ${l} goes ${until - now} ms before its named wait ends`);
    }
    this.#spin(verb + body, `${verb} of ${l}`, verb === "claim" ? role.asks : role.causes);
    const isNewClaim = verb === "claim" && !repeats && !role.mayClaim;
    if (verb === "claim") {
      if (role.asked !== "hard" || decodeRoleClaimRequest(body).mode === "hard") {
        role.lost = false;
        role.asked = undefined;
      }
      role.mayClaim = false;
      role.causes += 1;
    }
    if (role.barred && (isNewClaim || verb === "catchup")) {
      this.#fail(
        "only what it may get",
        `a ${verb} of ${l} goes out after a not_allowed for the present rights`
      );
    }
  }

  #judgeRelease(l: Letter, epoch: bigint, body: string, repeats: boolean): void {
    const role = this.#roles[l];
    const { mode } = decodeRoleReleaseRequest(body);
    const right =
      repeats && epoch === role.goes
        ? role.goesBy
        : !role.wants && role.handsBack
          ? "hand_back"
          : "release";
    if (mode !== right && !role.wants && epoch === role.heard && !role.gone && !role.barred) {
      this.#fail("the end", `role ${l} goes with the mode ${mode}, and the host's is ${right}`);
    }
    role.goes = epoch;
    role.goesBy = mode;
    if (epoch !== role.heard || role.barred) return;
    for (const m of role.mail) {
      const named = this.#owedEnds.get(m.name);
      if (named === undefined || named === epoch || m.ended || this.#isOpen(l, m.name)) continue;
      if (this.#waitsFor(l, m.copy.copy)) continue;
      this.#fail("the end", `role ${l} is released, and no receipt of ${m.name} named its epoch`);
    }
  }

  #readsAnew(l: Letter): void {
    for (const m of this.#roles[l].mail) this.#ready.delete(m.copy.copy);
  }

  #waitsFor(l: Letter, copy: string): boolean {
    return (["receipt", "refuse"] as const).some(
      (verb) => this.#now() < (this.#mayWait.get(verb + l + copy) ?? 0)
    );
  }

  #judgeBeat(end: boolean): void {
    const now = this.#now();
    const isFirstEnd = end && !this.#ended;
    if (this.#ended && !end) this.#fail("the end", "a heartbeat goes out after the last one");
    if (!end && now < this.#beatNotUntil) {
      const early = this.#beatNotUntil - now;
      this.#fail("heartbeat again", `a heartbeat goes ${early} ms before its named wait ends`);
    }
    if (!this.#beaten) for (const l of LETTERS) this.#judgeReadAgain(l);
    this.#ended ||= end;
    this.#beaten = true;
    this.#lastBeatAt = now;
    for (const l of LETTERS) {
      this.#roles[l].asks += 1;
      this.#roles[l].causes += 1;
    }
    const hasTime = this.#within === undefined && this.#stoppedIn === this.#inConnection();
    if (!end || (isFirstEnd && hasTime)) this.#judgeBeatAgain(end);
    this.#beatSent += 1;
    this.#beatOwed = true;
    if (isFirstEnd) this.#beats = [];
    if (this.#reconnects !== this.#beatCause) {
      this.#beats = [];
      this.#beatCause = this.#reconnects;
    }
    this.#beats.push(now);
    if (this.#beats.length > 3) {
      this.#beats.shift();
      if (now - (this.#beats[0] ?? 0) < PAUSE_MS) {
        this.#fail("no spin", `three heartbeats go out within ${PAUSE_MS} ms`);
      }
    }
  }

  #judgeBeatAgain(end: boolean): void {
    const within = end ? END_AGAIN_MS : BEAT_AGAIN_MS;
    const connection = this.#inConnection();
    const sent = this.#beatSent + 1;
    this.#later(within + 1, () => {
      if (!this.#up || connection !== this.#inConnection() || this.#ended !== end) return;
      if (this.#beatSent !== sent || !this.#beatOwed) return;
      const what = end ? "an end" : "a heartbeat";
      this.#fail("heartbeat again", `${what} had no answer, and none follows in ${within} ms`);
    });
  }

  #judgeReadAgain(l: Letter): void {
    const role = this.#roles[l];
    if (role.told !== "held") return;
    const { heard } = role;
    const connection = this.#inConnection();
    this.#later(READ_AGAIN_MS + 1, () => {
      if (connection !== this.#inConnection() || heard !== role.heard) return;
      if (!this.#isWorked(l) || this.#stopping || role.readIn === connection) return;
      if ((this.#mayWait.get(`catchup${l}`) ?? 0) > this.#now()) return;
      this.#fail(
        "only a new read",
        `${READ_AGAIN_MS} ms after a new connection's heartbeat, ${l}'s mail is not read again`
      );
    });
  }

  #isWorked(l: Letter): boolean {
    const role = this.#roles[l];
    return (
      this.#up &&
      this.#beaten &&
      role.told === "held" &&
      role.wants &&
      !role.barred &&
      !role.noLease &&
      !role.unsure &&
      !this.#dead.has(l + role.heard)
    );
  }

  #watch(): void {
    if (this.#over) return;
    for (const l of LETTERS) {
      const { due } = this.#roles[l];
      const now = this.#isWorked(l) ? this.#dueNow(l) : [];
      for (const what of due.keys()) if (!now.includes(what)) due.delete(what);
      for (const what of now) if (!due.has(what)) this.#awaitDue(l, what);
    }
  }

  #awaitDue(l: Letter, what: string): void {
    const { due } = this.#roles[l];
    const since = {};
    due.set(what, since);
    this.#clock.setTimer(ON_ITS_OWN_MS + 1, () => {
      if (this.#over || due.get(what) !== since || !this.#isWorked(l)) return;
      if (!this.#dueNow(l).includes(what)) return;
      this.#fail("each on its own", `${what} has waited for ${ON_ITS_OWN_MS} ms`);
    });
  }

  #dueNow(l: Letter): string[] {
    const role = this.#roles[l];
    const due: string[] = [];
    if (this.#ended) return due;
    for (const { name, copy, ended } of role.mail) {
      if (this.#owedEnds.get(name) !== 0n || ended || this.#waitsFor(l, copy.copy)) continue;
      due.push(`the end of ${name}`);
    }
    const isFull = role.open.length + role.onWay >= MOST_OPEN;
    if (isFull || role.taken !== role.carried || role.mailOpen || this.#stopping) return due;
    const first = role.mail.find(
      (m) =>
        isGiven(m) &&
        !m.ended &&
        !m.missed &&
        this.#sees(this.#rights, l, m) &&
        !this.#record.has(m.name) &&
        !this.#isOpen(l, m.name)
    );
    if (first === undefined || this.#untaken.has(first.name)) return due;
    const { copy } = first.copy;
    if (this.#brought.has(copy) && this.#ready.has(copy)) due.push(first.name);
    return due;
  }

  #spin(key: string, what: string, causes: number): void {
    const now = this.#now();
    const last = this.#went.get(key);
    let used = last?.seen ?? 0;
    if (last !== undefined && now - last.at < PAUSE_MS) {
      if (last.used === causes) {
        this.#later(1, () => {
          if (this.#lastBeatAt >= now) return;
          this.#fail(
            "no spin",
            `the same ${what} went again after ${now - last.at} ms, and nothing had moved`
          );
        });
      }
      used = causes;
    }
    this.#went.set(key, { at: now, used, seen: causes });
  }

  #moves(l: Letter): void {
    this.#roles[l].causes += 1;
  }

  #allMove(): void {
    this.#reconnects += 1;
    this.#beatNotUntil = 0;
    for (const l of LETTERS) {
      const role = this.#roles[l];
      role.begun += 1;
      role.causes += 1;
      role.asks += 1;
      role.mayClaim = true;
    }
  }

  #judgeAnswer(
    verb: Verb,
    l: Letter,
    under: string,
    epoch: bigint,
    copy: string,
    body: string,
    raw: string,
    newest: boolean
  ): void {
    const role = this.#roles[l];
    const { result: word, retry_after_ms: retry } = JSON.parse(raw) as {
      result: string;
      retry_after_ms?: number;
    };
    const present = under === this.#underRights();
    const isEnd = verb === "receipt" || verb === "refuse";
    const isOver =
      (verb === "catchup" && (epoch !== role.heard || role.noLease)) ||
      (isEnd && !role.mail.some((m) => m.copy.copy === copy && this.#owedEnds.has(m.name)));
    const obliges = newest && present && !isOver;
    if (newest && !SETTLES_NOTHING.has(word)) {
      const since = role.owed.get(verb + copy);
      if (since !== undefined && verb === "catchup" && role.pushedAt > since) this.#moves(l);
      role.owed.delete(verb + copy);
    }
    if (asksWho(verb) && role.holdOpen?.rights === under) role.holdOpen = undefined;
    if (
      verb === "catchup" &&
      role.mailOpen?.rights === under &&
      role.mailOpen.body === String(epoch)
    ) {
      role.mailOpen = undefined;
    }
    if (verb === "release" && word !== "" && word !== "unavailable") {
      role.gone ||= word !== "a_later_word";
      this.#settled(l);
    }
    if (
      obliges &&
      ((word === "not_allowed" && verb === "catchup") || raw.includes('"reason":"not_allowed"'))
    ) {
      role.barred = true;
    }
    this.#judgeHolder(verb, l, raw, obliges);
    if (
      (word === "claim_again" || word === "no_lease") &&
      this.#now() - role.claimedAgainAt >= MINUTE_MS
    ) {
      role.asks += 1;
      role.claimedAgainAt = this.#now();
    }
    switch (word) {
      case "held": {
        const answer = decodeRoleClaimAnswer(raw);
        if (answer.result !== "held" || answer.holder_epoch === role.heard) break;
        if (newest) this.#hears(l, answer.holder_epoch);
        else role.mayHear = answer.holder_epoch;
        break;
      }
      case "page": {
        const answer = decodeRoleCatchupAnswer(raw);
        if (answer.result !== "page") break;
        if (answer.next > decodeRoleCatchupRequest(body).after) {
          role.steppedAt = this.#now();
          this.#moves(l);
        }
        if (epoch === role.heard && present) {
          for (const c of answer.copies) {
            this.#brought.set(c.copy, c);
            if (obliges) this.#ready.add(c.copy);
          }
        }
        break;
      }
      case "superseded": {
        if (role.supersededOf !== epoch) {
          role.supersededOf = epoch;
          role.supersededAt = this.#now();
        }
        role.mayLose = true;
        this.#settled(l, epoch === role.heard ? "" : copy);
        if (newest && present) this.#dead.add(l + epoch);
        if (!obliges || epoch !== role.heard) break;
        this.#forgetPages(l);
        const out = this.#out;
        this.#later(LOST_WITHIN_MS, () => {
          if (out === this.#out && epoch === role.heard && role.told === "held") {
            this.#fail(
              "epoch",
              `5 seconds after a superseded, the host still takes role ${l} for held`
            );
          }
        });
        break;
      }
      case "unavailable":
        if (!obliges) break;
        this.#notUntil.set(verb + l + copy, this.#now() + (retry ?? 0));
        this.#mayWait.set(verb + l + copy, this.#now() + Math.max(retry ?? 0, 1_000) * LONGER);
        break;
      case "no_lease":
        role.unsure = true;
        break;
      case "claim_again":
        role.noLease ||= epoch === role.heard;
        if (!role.wants) this.#settled(l, copy);
        break;
      case "done":
        role.steppedAt = this.#now();
        this.#moves(l);
        this.#settled(l, copy);
        break;
    }
    this.#say(() => `     ${verb} ${l}: ${word}`);
  }

  #hears(l: Letter, epoch: bigint): void {
    const role = this.#roles[l];
    role.heard = epoch;
    role.mayHear = 0n;
    role.newerTold = 0;
    role.mayLose = false;
    role.noLease = false;
    role.unsure = false;
    role.steppedAt = this.#now();
    this.#forgetPages(l);
    this.#moves(l);
  }

  #judgeHolder(verb: Verb, l: Letter, raw: string, obliges: boolean): void {
    if (verb !== "claim" && verb !== "read") return;
    const role = this.#roles[l];
    const { result, reason, holder, holder_epoch } = JSON.parse(raw) as {
      result: string;
      reason?: string;
      holder?: { session: string; client_instance_id: string; handed_back: boolean } | null;
      holder_epoch?: number;
    };
    if (result !== "lease" && reason !== "held_by_other") return;
    if (holder?.session !== this.#env?.session) {
      role.mayLose = true;
      return;
    }
    if (!obliges) return;
    if (holder?.client_instance_id !== this.#env?.process) {
      role.mayLose = false;
      return;
    }
    if (result !== "lease" || !role.lost || role.asked !== undefined) return;
    if (holder?.handed_back === true) return;
    const epoch = BigInt(holder_epoch ?? 0);
    const connection = this.#inConnection();
    this.#later(RELEASED_WITHIN_MS + 1, () => {
      if (!this.#up || connection !== this.#inConnection() || this.#ended) return;
      if (!role.lost || role.asked !== undefined || role.goes === epoch) return;
      this.#fail("epoch", `the late epoch of ${l} is not released, and the host had heard lost`);
    });
  }

  #forgetPages(l: Letter): void {
    this.#roles[l].begun += 1;
    for (const m of this.#roles[l].mail) this.#brought.delete(m.copy.copy);
  }

  #settled(l: Letter, copy = ""): void {
    for (const m of this.#roles[l].mail) {
      if (copy !== "" && m.copy.copy !== copy) continue;
      this.#owedEnds.delete(m.name);
    }
  }

  #judgeHandle(l: Letter, m: Stored, copy: RoleMailCopy, envelope: Envelope): void {
    const role = this.#roles[l];
    const brought = this.#brought.get(copy.copy);
    if (role.told !== "held") {
      this.#fail(
        "epoch",
        `the host gets ${m.name}, and it was last told ${role.told} of role ${l}`
      );
    } else if (!isGiven(m)) {
      this.#fail("only what it may get", `the host gets ${m.name}, which is ${m.kind}`);
    } else if (!this.#sees(this.#rights, l, m)) {
      this.#fail(
        "only what it may get",
        `the host gets ${m.name}, which the present rights do not see`
      );
    } else if (brought === undefined) {
      this.#fail(
        "only a new read",
        `the host gets ${m.name}, which no page brought in the present hold, connection and rights`
      );
    } else if (!isDeepStrictEqual([copy, envelope], [brought, decodeEnvelope(brought.body)])) {
      this.#fail("only a new read", `the host gets ${m.name} other than its page gave it`);
    } else if (this.#owedEnds.has(m.name)) {
      this.#fail("order", `${m.name} comes back while its receipt has no answer`);
    }
    if (this.#isOpen(l, m.name))
      this.#fail("order", `the host gets ${m.name} beside its open call`);
    for (const earlier of role.mail) {
      if (earlier === m) return;
      if (
        !earlier.ended &&
        !earlier.missed &&
        isGiven(earlier) &&
        this.#sees(this.#rights, l, earlier) &&
        !this.#record.has(earlier.name) &&
        !this.#isOpen(l, earlier.name) &&
        !this.#untaken.has(earlier.name)
      ) {
        this.#fail("order", `the host gets ${m.name} before ${earlier.name}`);
        return;
      }
    }
  }

  #leftOpen(l: Letter): string {
    const left = this.#roles[l].mail.find(
      ({ name }) => this.#isOpen(l, name) || this.#owedEnds.has(name)
    );
    return left?.name ?? "";
  }

  #isUnderWay(l: Letter): boolean {
    const { told, wants, goes, heard } = this.#roles[l];
    return (told === "held" || (!wants && goes !== heard)) && !this.#dead.has(l + heard);
  }

  #isOpen(l: Letter, what: string): boolean {
    return this.#roles[l].open.some((call) => call.what === what);
  }

  #judgeStart(l: Letter, call: HostCall): void {
    const role = this.#roles[l];
    if (call.count !== role.taken) {
      this.#fail(
        "the number",
        `${call.what} carries ${call.count}, and the library has taken in ${role.taken}`
      );
    }
    if (role.taken === role.carried) return;
    role.carried = role.taken;
    const { off } = role;
    const later = off !== undefined && role.open.some((x) => isLater(x, off));
    const rest = this.#now() - role.lastOffAt;
    if (later || rest < FIRST_WAIT_MS) {
      this.#fail(
        "order",
        `the host gets ${call.what} ${rest} ms after the last answer to what it put off, with a later call open: ${later}`
      );
    }
    role.off = undefined;
  }

  #judgeTaken(l: Letter, call: HostCall, word: Answer): void {
    const role = this.#roles[l];
    this.#untaken.delete(call.what);
    const m = role.mail.find(({ name }) => name === call.what);
    if (word !== "not now" && m !== undefined && !m.ended && this.#isUnderWay(l)) {
      if (!this.#owedEnds.has(m.name)) this.#owedEnds.set(m.name, 0n);
    }
    const first = role.off;
    if (word === "not now") {
      role.taken += 1;
      if (first === undefined || isLater(first, call)) role.off = call;
      if (call.begun !== role.begun) {
        this.#moves(l);
        this.#readsAnew(l);
        if (m !== undefined) this.#brought.delete(m.copy.copy);
      }
    }
    if (word === "not now" || (first !== undefined && isLater(call, first))) {
      role.lastOffAt = this.#now();
    }
  }

  #judgeShown(l: Letter, m: Stored): void {
    this.#waits.delete(m.name);
    for (const earlier of this.#roles[l].mail) {
      if (earlier === m) return;
      if (
        this.#waits.has(earlier.name) &&
        !earlier.missed &&
        !earlier.ended &&
        !this.#record.has(earlier.name) &&
        this.#sees(this.#rights, l, earlier)
      ) {
        this.#fail(
          "the number",
          `the host shows ${m.name} past ${earlier.name}, which it has put off`
        );
      }
    }
  }

  #judgeGap(l: Letter, at: number): void {
    const role = this.#roles[l];
    if (role.told !== "held") {
      this.#fail("epoch", `the host gets a gap, and it was last told ${role.told} of role ${l}`);
    }
    if (role.saved >= at && role.savedIn === this.#env?.process) {
      this.#fail("order", `the host gets a gap of ${l} again that it has saved`);
    }
    if (this.#isOpen(l, `gap ${l} ${at}`)) {
      this.#fail("order", `the host gets a gap of ${l} beside its open call`);
    }
  }

  #judgeEnd(verb: "receipt" | "refuse", m: Stored): void {
    const record = this.#record.get(m.name);
    if (verb === "receipt" && record !== "handled") {
      this.#fail("no loss", `a receipt ends ${m.name}, and the host has no record of it`);
    } else if (verb === "refuse" && m.kind !== "broken" && record !== "never") {
      this.#fail("no loss", `a refusal ends ${m.name}, which the host did not refuse`);
    }
  }

  #holdsNow(l: Letter): boolean {
    const { lease } = this.#roles[l];
    return (
      lease !== undefined &&
      !lease.released &&
      !lease.handedBack &&
      this.#out !== undefined &&
      lease.session === this.#env?.session &&
      lease.process === this.#env.process
    );
  }

  #judgeTold(l: Letter, told: Told): void {
    if (told === "held") return;
    const role = this.#roles[l];
    const { lease } = role;
    this.#settled(l);
    if (told === "pending" && role.barred) {
      this.#fail(
        "only what it may get",
        `the host is told that role ${l} is pending, and the present rights do not allow it`
      );
    }
    if (told !== "lost") return;
    if (!role.mayLose) {
      this.#fail("epoch", `the host is told that role ${l} is lost, and no answer has said so`);
    }
    if (
      lease?.released === false &&
      lease.process === this.#env?.process &&
      lease.session !== this.#env.session
    ) {
      this.#fail(
        "epoch",
        `the host is told that role ${l} is lost, and the last session of its own process has it`
      );
    }
    if (role.told !== "held" || lease === undefined) return;
    if (
      !lease.released &&
      lease.session === this.#env?.session &&
      lease.process !== this.#env.process &&
      this.#lives(lease) &&
      this.#now() - role.supersededAt < LOST_WITHIN_MS - 1_000
    ) {
      this.#fail(
        "epoch",
        `the host is told that role ${l} is lost, and another process of its session has it`
      );
    }
    if (this.#holdsNow(l) && role.heard === lease.epoch) {
      this.#fail(
        "epoch",
        `the host is told that role ${l} is lost, and the service has the session as its holder`
      );
    }
  }

  #judgeQuiet(): void {
    const { faults, stuck } = this.#run;
    for (const l of LETTERS) {
      if (stuck?.endsWith(` ${l}`)) continue;
      const role = this.#roles[l];
      const { lease } = role;
      const other = lease !== undefined && !lease.released && lease.session === OTHER_SESSION;
      const want = role.wants && this.#sees(this.#rights, l) && !other && role.told !== "lost";
      const holds = this.#holdsNow(l);
      const held = role.told === "held";
      if (want && !holds) {
        this.#fail(
          "at the end",
          `the host wants role ${l}, nobody else has it, and it is not held`
        );
      } else if (want && !held) {
        this.#fail("at the end", `role ${l} is held, and its host was last told ${role.told}`);
      } else if (!want && holds) {
        this.#fail("at the end", `the session still holds role ${l}, which it should not`);
      } else if (!want && role.wants && held) {
        this.#fail("at the end", `the host still takes role ${l} for held`);
      }
      if (!want) continue;
      for (const m of role.mail) {
        if (!this.#sees(this.#rights, l, m) || m.ended !== (m.kind === "newer")) continue;
        if (m.kind === "newer") {
          this.#fail("no loss", `${m.name} is newer than the library knows, and it is gone`);
        } else {
          this.#fail("at the end", `${m.name} (${m.kind}) is still in the mailbox`);
        }
      }
      if (role.gapAt > role.saved) {
        this.#fail("at the end", `the host has not saved the last gap of role ${l}`);
      }
    }
    if (stuck !== undefined && !this.#hits.has(stuck)) {
      this.#fail("the run", `no ${stuck} went out in ${nameOf(this.#run)}`);
    }
    const [only, ...others] = faults;
    if (only !== undefined && others.length === 0 && !this.#hits.has(only.call)) {
      this.#fail("the run", `the call ${only.call} never went out, so its fault did not happen`);
    }
  }
}

function isMine(lease: Lease | undefined, env: Env, epoch: bigint): boolean {
  return (
    lease !== undefined && !lease.released && lease.session === env.session && lease.epoch === epoch
  );
}

/** Whether `call` stands behind `other`. A gap has no fixed place among the messages of its page,
 * so of a gap and a message only one that also started later does. */
function isLater(call: HostCall, other: HostCall): boolean {
  const isFixed = !call.isGap && !other.isGap;
  return call.place > other.place && (isFixed || call.nth > other.nth);
}

function isGiven({ kind }: Stored): boolean {
  return kind !== "broken" && kind !== "newer";
}

function asksWho(verb: Verb): boolean {
  return verb === "claim" || verb === "read" || verb === "release";
}

function unavailable(verb: Verb, retry: number): string {
  const answer = { result: "unavailable", retry_after_ms: retry } as const;
  if (verb === "claim") return encodeRoleClaimAnswer(answer);
  if (verb === "read") return encodeRoleLeaseRead(answer);
  return verb === "catchup" ? encodeRoleCatchupAnswer(answer) : encodeRoleEndAnswer(answer);
}

function unreadable(verb: Verb, body: string): string {
  const after = verb === "catchup" ? decodeRoleCatchupRequest(body).after : 0n;
  if (after === 0n) return '{"protocol":1,"result":"a_later_word"}';
  return JSON.stringify({
    protocol: 1,
    result: "page",
    next: Number(after),
    more: true,
    gap_at: null,
    copies: [],
  });
}
