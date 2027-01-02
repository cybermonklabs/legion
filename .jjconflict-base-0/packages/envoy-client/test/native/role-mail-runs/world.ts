import { isDeepStrictEqual } from "node:util";
import { decodeEnvelope, type Envelope } from "@legion/contracts";
import {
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
import type { RoleAnswer } from "../../../src/native/role";
import { envelopeText } from "../envelope-text";
import {
  asksWho,
  type Call,
  keyOf,
  readAnswer,
  readCall,
  unavailable,
  unreadable,
  type Verb,
} from "./calls";
import {
  type FaultAt,
  kindOf,
  type Letter,
  type MessageKind,
  type Rights,
  type Run,
  type Runs,
  type Step,
  type Went,
} from "./data";
import { Timeline } from "./timeline";

const LETTERS = ["a", "b"] as const;
const FIRST_WAIT_MS = 5_000;
const MOST_OPEN = 16;
const PAUSE_MS = 400;
const FAILS_AFTER_MS = 1_000;
const LOST_WITHIN_MS = 5_500;
const MOST_CALLS = 2_000;
const SILENT_AFTER_MS = 2 * 60_000;
const SOON_MS = 1_000;
const READ_AGAIN_MS = 10_000;
const BEAT_AGAIN_MS = 40_000;
const BEAT_EVERY_MS = 91_000;
const LONGEST_WAIT_MS = 375_000;
const SAID_WITHIN_MS = 5 * 60_000;
const END_AGAIN_MS = 10_000;
const LONGEST_BEAT_WAIT_MS = 30_000;
const GONE_AFTER_MS = 60 * 60_000;
const LONGER = 1.25;
const GAP_PUSHES_MS = 5 * 60_000;
const OTHER_SESSION = "01a2a80a-e8ad-7241-9081-1218b905fdad";
const SESSION_BASE = "01a2a80a-e8ad-7241-9081-1218b905fe";
const BEGIN_MS = 1_800_000_000_000;
const MINUTE_MS = 60_000;
const SETTLE_TURNS = 4;
const HEARS = "only what it has to hear";

export type Answer = "handled" | "handled before" | "not now" | "never";
export const TOLD = ["held", "pending", "lost", "not allowed", "newer", "no answer"] as const;
export type Told = (typeof TOLD)[number];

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
  readonly refusal: string;
}

export type StartClient = (outside: Outside, env: Env) => Client;

export interface Outside {
  readonly clock: Timeline;
  readonly names: Runs["world"]["roles"];
  letterOf(role: { readonly role: string; readonly project: string }): Letter | undefined;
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
  unreadable(role: Letter, copy: string): boolean;
  tell(role: Letter, told: Told): void;
  asksWho(role: Letter): void;
}

export interface Outcome {
  readonly broken: readonly string[];
  readonly log: readonly string[];
  readonly host: Record<Letter, readonly string[]>;
  readonly calls: readonly Went[];
}

type Holder = RoleLeaseHolder | null | undefined;
type Page = Extract<RoleCatchupAnswer, { readonly result: "page" }>;
interface Lease {
  readonly session: string;
  readonly process: string;
  readonly epoch: bigint;
  rights: Rights;
  released: boolean;
  handedBack: boolean;
  backAt: number;
  readonly at: number;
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
  readonly count: number;
  mood: Mood;
  readonly gapAt: number | undefined;
  readonly decide: () => Answer;
  readonly answer: (answer: Answer) => number;
  readonly at: At;
  readonly begun: number;
  readonly nth: number;
  off: boolean;
  arrived: boolean;
  endsAt: number;
  swept: boolean;
}

interface At {
  readonly call: string;
  readonly at: number;
  readonly due: FaultAt | undefined;
  readonly can: Set<string>;
}

interface Going {
  readonly at: number;
  readonly used: number;
  readonly seen: number;
}

interface KnownGap {
  readonly after: number;
  bound: number;
  came: boolean;
}

interface Reading {
  readonly reached: number;
  readonly isOver: boolean;
}

const UNREAD: Reading = { reached: 0, isOver: false };

interface Sent {
  readonly body: Verb;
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

interface RoleState extends Present {
  lease: Lease | undefined;
  isHolderHidden: boolean;
  readonly mail: Stored[];
  gapAt: number;
  wants: boolean;
  forcedAt: number;
  gaveUpAt: number;
  modeAt: number;
  readonly gapsSaved: Set<number>;
  begun: number;
  causes: number;
  asks: number;
  readonly answers: string[];
}

interface Present {
  told: Told | undefined;
  open: HostCall[];
  underWay: HostCall[];
  working: boolean;
  worksUntil: number;
  readonly gapsGiven: Set<number>;
  readonly gapsKnown: Map<number, KnownGap>;
  readonly gapsDue: Set<number>;
  readonly savedHere: Set<number>;
  gapsOff: HostCall[];
  reading: Reading;
  readonly unhanded: Set<string>;
  isHeldAtStop: boolean;
  back: number;
  taken: number;
  carried: number;
  onWay: number;
  off: HostCall | undefined;
  lastOffAt: number;
  heard: bigint;
  mayHear: bigint;
  goes: bigint;
  goesBy: RoleReleaseMode | undefined;
  goesAt: number;
  handsBack: boolean;
  gone: bigint;
  noLease: boolean;
  unsure: boolean;
  barred: boolean;
  shut: boolean;
  refused: boolean;
  toldToClaim: boolean;
  claimedAsToldAt: number;
  isClaimToldToWait: boolean;
  claimedAgainAt: number;
  lost: boolean;
  asked: RoleClaimMode | undefined;
  askedAt: number;
  wordAt: number;
  twiceAt: number;
  isUp: boolean;
  claimed: RoleClaimMode | undefined;
  askSent: boolean;
  heldSinceAsk: boolean;
  askedOf: bigint;
  askUnclear: boolean;
  isSeenFree: boolean;
  unnamedAt: number | undefined;
  forcedBlindAt: number;
  mayLose: boolean;
  mayPend: boolean;
  mayBar: boolean;
  mayHearAgain: boolean;
  lostAgain: boolean;
  named: string | undefined;
  lostTo: string | undefined;
  newerTold: number;
  toldNewer: boolean;
  silentAt: number;
  supersededOf: bigint | undefined;
  supersededAt: number;
  notAllowedAt: number;
  otherAt: number;
  waitsSince: number;
  ownAt: number;
  whoAt: number;
  steppedAt: number;
  pushedAt: number;
  readIn: string;
  holdOpen: Sent | undefined;
  mailOpen: { readonly at: number; readonly rights: string; readonly mark: string } | undefined;
  due: Map<string, object>;
  unanswered: Map<string, Call>;
  unheardSince: Map<string, number>;
  owed: Map<string, number>;
  began: Map<string, number>;
  besideFrom: number | undefined;
  mayReadAt: number;
  readAt: number;
  claimDueAt: number;
  namedAt: number;
  toldAt: number;
  ownNameSince: number | undefined;
  isGivenUp: boolean;
  yields: boolean;
  keeperRead: boolean;
  keeps: boolean;
}

function newPresent(now: number): Present {
  return {
    told: undefined,
    open: [],
    underWay: [],
    working: false,
    worksUntil: Number.NEGATIVE_INFINITY,
    gapsGiven: new Set(),
    gapsKnown: new Map(),
    gapsDue: new Set(),
    savedHere: new Set(),
    gapsOff: [],
    reading: UNREAD,
    unhanded: new Set(),
    isHeldAtStop: false,
    back: 0,
    taken: 0,
    carried: 0,
    onWay: 0,
    off: undefined,
    lastOffAt: Number.NEGATIVE_INFINITY,
    heard: 0n,
    mayHear: 0n,
    goes: 0n,
    goesBy: undefined,
    goesAt: Number.NEGATIVE_INFINITY,
    handsBack: false,
    gone: 0n,
    noLease: false,
    unsure: false,
    barred: false,
    shut: false,
    refused: false,
    toldToClaim: false,
    claimedAsToldAt: Number.NEGATIVE_INFINITY,
    isClaimToldToWait: false,
    claimedAgainAt: Number.NEGATIVE_INFINITY,
    lost: false,
    asked: undefined,
    askedAt: Number.NEGATIVE_INFINITY,
    wordAt: Number.NEGATIVE_INFINITY,
    twiceAt: Number.NEGATIVE_INFINITY,
    isUp: false,
    claimed: undefined,
    askSent: false,
    heldSinceAsk: false,
    askedOf: 0n,
    askUnclear: false,
    isSeenFree: false,
    unnamedAt: undefined,
    forcedBlindAt: Number.NEGATIVE_INFINITY,
    mayLose: false,
    mayPend: false,
    mayBar: false,
    mayHearAgain: false,
    lostAgain: false,
    named: undefined,
    lostTo: undefined,
    newerTold: 0,
    toldNewer: false,
    silentAt: Number.NEGATIVE_INFINITY,
    supersededOf: undefined,
    supersededAt: Number.NEGATIVE_INFINITY,
    notAllowedAt: Number.NEGATIVE_INFINITY,
    otherAt: Number.NEGATIVE_INFINITY,
    waitsSince: Number.NEGATIVE_INFINITY,
    ownAt: Number.NEGATIVE_INFINITY,
    whoAt: Number.NEGATIVE_INFINITY,
    steppedAt: now,
    pushedAt: Number.NEGATIVE_INFINITY,
    readIn: "",
    holdOpen: undefined,
    mailOpen: undefined,
    due: new Map(),
    unanswered: new Map(),
    unheardSince: new Map(),
    owed: new Map(),
    began: new Map(),
    besideFrom: undefined,
    mayReadAt: Number.NEGATIVE_INFINITY,
    readAt: Number.NEGATIVE_INFINITY,
    claimDueAt: Number.NEGATIVE_INFINITY,
    namedAt: Number.NEGATIVE_INFINITY,
    toldAt: Number.NEGATIVE_INFINITY,
    ownNameSince: undefined,
    isGivenUp: false,
    yields: false,
    keeperRead: false,
    keeps: false,
  };
}

function newRoleState(): RoleState {
  return {
    ...newPresent(BEGIN_MS),
    lease: undefined,
    isHolderHidden: false,
    mail: [],
    gapAt: 0,
    wants: false,
    forcedAt: Number.NEGATIVE_INFINITY,
    gaveUpAt: Number.NEGATIVE_INFINITY,
    modeAt: Number.NEGATIVE_INFINITY,
    gapsSaved: new Set(),
    begun: 0,
    causes: 0,
    asks: 0,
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
  #ownNameUntil = 0;
  #claimsWaitUntil = 0;
  #isOtherGone = false;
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
  #upAt = 0;
  #lastFault = 0;
  #over = false;
  #reconnects = 0;
  #beatCause = 0;
  #beats: number[] = [];
  #beaten = false;
  #beatSent = 0;
  #beatOwed = false;
  #beatNotUntil = 0;
  #goneAt: number | undefined;
  #stoppedOn: string | undefined;
  #within: number | undefined;
  #stoppedAt = 0;
  #lastBeatAt = Number.NEGATIVE_INFINITY;
  readonly #beatAt = new Map<string, number>();
  readonly #counts = new Map<string, number>();
  readonly #at: At[] = [];
  readonly #acted = new Map<string, number>();
  #inOrder = 0;
  readonly #record = new Map<string, Answer>();
  readonly #asked = new Map<string, number>();
  readonly #brought = new Map<string, RoleMailCopy[]>();
  readonly #firstPages = new Map<string, number>();
  #pages = 0;
  #nth = 0;
  readonly #ready = new Set<string>();
  readonly #waits = new Set<string>();
  readonly #untaken = new Set<string>();
  readonly #owedEnds = new Map<string, bigint>();
  readonly #decidedAt = new Map<string, number>();
  readonly #lastWent = new Map<string, Going>();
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
      calls: this.#at,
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

  #note(kind: string, l?: Letter): At {
    const key = l === undefined ? kind : `${kind} ${l}`;
    const n = (this.#counts.get(key) ?? 0) + 1;
    this.#counts.set(key, n);
    const isStuck = key === this.#run.stuck;
    if (isStuck) this.#acted.set(key, n);
    const due = isStuck
      ? { call: key, fault: { name: "request_lost", on: [] } }
      : this.#run.faults.find(
          (f) =>
            kindOf(f.call) === key && n >= Number(f.call.slice(key.length + 1)) && this.#isDue(f)
        );
    const at = { call: `${key} ${n}`, at: this.#now() - BEGIN_MS, due, can: new Set<string>() };
    this.#at.push(at);
    return at;
  }

  #isDue({ call, fault }: FaultAt): boolean {
    return (this.#acted.get(call) ?? 0) < (fault.times ?? 1);
  }

  #meets({ due, can }: At, name: string): boolean {
    can.add(name);
    if (due?.fault.name !== name || this.#run.stuck !== undefined || !this.#isDue(due))
      return false;
    this.#acted.set(due.call, (this.#acted.get(due.call) ?? 0) + 1);
    this.#say(() => `     fault: ${name}`);
    this.#faultAt(this.#now() + ms(due.fault.after));
    return true;
  }

  #meetsAfter(
    at: At,
    names: readonly string[],
    after: number,
    holds: () => boolean,
    then: (name: string) => void = () => {}
  ): void {
    const { due } = at;
    const waits = due !== undefined && names.includes(due.fault.name) && this.#isDue(due);
    const count = (by: number) => {
      if (waits) this.#acted.set(due.call, (this.#acted.get(due.call) ?? 0) + by);
    };
    count(1);
    this.#later(after, () => {
      count(-1);
      if (!holds()) return;
      for (const name of names) if (this.#meets(at, name)) then(name);
    });
  }

  #faces(lives: () => boolean, at: At, kind: string, slow: number): void {
    const connection = this.#connection;
    const half = ms(this.#runs.world.answer_after) / 2;
    const stands = () => lives() && connection === this.#connection && this.#up;
    const names = this.#runs.faults.filter(({ on }) => on.includes(kind)).map(({ name }) => name);
    for (const name of names) if (name.startsWith("request_")) this.#meets(at, name);
    this.#meetsAfter(at, ["connection_breaks"], half, stands, () => this.#breakConnection());
    const answers = names.filter((name) => name.startsWith("answer_"));
    this.#meetsAfter(at, answers, 2 * half + slow, stands);
  }

  #comes(what: string): void {
    if (this.#run.script.seen?.[this.#inOrder] === what) this.#inOrder += 1;
  }

  #faultAt(at: number): void {
    this.#lastFault = Math.max(this.#lastFault, at);
  }

  #sees(rights: Rights, l: Letter, stored?: Stored): boolean {
    return rights !== "narrow" || (l !== "b" && stored?.kind !== "hidden");
  }

  #underRights(): string {
    return `${this.#rights}${this.#reconnects}`;
  }

  #inConnection(): string {
    return `${this.#processes}.${this.#sessions}.${this.#reconnects}`;
  }

  #standing(): string {
    return `${this.#connection}.${this.#reconnects}`;
  }

  #outside(env: Env): Outside {
    const token = {};
    this.#out = token;
    this.#env = env;
    const lives = () => this.#out === token;
    return {
      clock: this.#clock,
      names: this.#runs.world.roles,
      letterOf: ({ role, project }) => {
        const { roles } = this.#runs.world;
        const l = LETTERS.find((x) => roles[x].role === role && roles[x].project === project);
        if (l === undefined) {
          this.#fail(
            "the limits",
            `the host is called for ${role} of ${project}, no role of the file`
          );
        }
        return l;
      },
      call: (verb, rights, body, answer) => {
        if (lives()) this.#call(lives, env, verb, rights, body, answer);
      },
      heartbeat: (end, answer) => {
        if (lives()) this.#heartbeat(lives, env, end, answer);
      },
      handle: (l, copy, envelope, count, answer) =>
        !lives() || this.#handle(lives, l, copy, envelope, count, answer),
      gap: (l, at, count, answer) => !lives() || this.#gap(lives, l, at, count, answer),
      unreadable: (l, copy) => lives() && this.#unreadable(l, copy),
      tell: (l, told) => {
        if (lives()) this.#tell(lives, l, told);
      },
      asksWho: (l) => this.#moves(l),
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
    let call: Call;
    try {
      call = readCall(this.#runs.world.roles, verb, body);
    } catch (error) {
      this.#fail(
        "the limits",
        `${verb} ${body} cannot be read, or names no role of the file: ${String(error)}`
      );
      return;
    }
    this.#calls += 1;
    if (this.#calls >= MOST_CALLS) {
      if (this.#calls === MOST_CALLS) {
        this.#fail("the limits", `${MOST_CALLS} calls go out in one run`);
      }
      return;
    }
    const { l, key } = call;
    const role = this.#roles[l];
    this.#say(() => `${verb} ${l} ${body.replace(/^.*?"project":"\w+",?/, "")}`);
    const at = this.#note(verb, l);
    this.#judgeCall(call, env, rights);
    const sentAt = this.#now();
    role.unanswered.set(key, call);
    if (!role.unheardSince.has(key)) role.unheardSince.set(key, sentAt);
    if (!role.owed.has(key)) role.owed.set(key, sentAt);
    if (!role.began.has(key)) role.began.set(key, sentAt);
    this.#lastSent.set(key, sentAt);
    if (!this.#up) return;
    const connection = this.#connection;
    const under = this.#underRights();
    const { world } = this.#runs;
    const half = ms(world.answer_after) / 2;
    const slow = ms(world.slow[`${verb} ${l}`]) + ms(this.#run.script.slow?.[`${verb} ${l}`]);
    const reply = (raw: string, after: number) =>
      this.#later(after, () => {
        if (!stands()) return;
        this.#judgeAnswer(call, env, under, readAnswer(call, raw), sentAt);
        answer(raw);
      });
    const stands = () => lives() && connection === this.#connection && this.#up;
    const misses = (m: Stored): boolean => {
      if (role.off !== undefined) return false;
      const { due } = at;
      const isMissed = due?.fault.name === "page_misses_one" && this.#isDue(due);
      this.#meetsAfter(at, ["page_misses_one"], half + slow, stands, () => {
        m.missed = true;
      });
      return isMissed;
    };
    const serve = (after: number, then: (raw: string) => void) =>
      this.#later(after, () => then(this.#serve(call, env, rights, misses)));
    const nothing = () => {};
    const answered = (raw: string) => reply(raw, half + slow);
    const fault = at.due?.fault;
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
        serve(half, () => reply(unreadable(call), half + slow));
        break;
      case "answer_unavailable":
        this.#later(half, () =>
          this.#say(() => `     the service does nothing about this ${verb} of ${l}`)
        );
        reply(unavailable(verb, ms(fault.after)), 2 * half + slow);
        break;
      default:
        serve(half, answered);
    }
    this.#faces(lives, at, verb, slow);
    const wants = () => lives() && role.wants;
    this.#meetsAfter(at, ["host_lets_go", "host_hands_back"], half, wants, (name) => {
      const handsBack = name === "host_hands_back";
      this.#say(() => `== the host lets role ${l} go, handed back: ${handsBack}`);
      this.#givesUp(l, handsBack);
      if (handsBack) this.#client?.handBack(l);
      else this.#client?.release(l);
      this.#gaveUp(l);
    });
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
      this.#upAt = this.#now();
      this.#beaten = false;
      this.#wantsBeat();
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
    const at = this.#note("push", l);
    const { epoch, rights } = lease;
    const connection = this.#connection;
    const client = this.#client;
    this.#later(ms(this.#runs.world.answer_after) / 2, () => {
      if (!this.#up || connection !== this.#connection) return;
      if (rights !== this.#rights || client !== this.#client) return;
      if (this.#meets(at, "push_lost")) return;
      this.#say(() => `push ${l}`);
      role.pushedAt = this.#now();
      this.#moves(l);
      client?.push(this.#runs.world.roles[l].role, epoch);
    });
  }

  #stateOf({ session, process }: Lease): RoleLeaseHolder["holder_state"] {
    if (session === OTHER_SESSION) return this.#isOtherGone ? "gone" : "live";
    const at = this.#beatAt.get(session + process);
    const age = at === undefined ? Number.POSITIVE_INFINITY : this.#now() - at;
    if (age <= ms(this.#runs.world.live_for)) return "live";
    return age <= GONE_AFTER_MS ? "unresponsive" : "gone";
  }

  #lives(lease: Lease): boolean {
    return this.#stateOf(lease) === "live";
  }

  #holding(l: Letter): Lease | undefined {
    const { lease } = this.#roles[l];
    if (lease === undefined || lease.released) return undefined;
    const isOver = lease.handedBack && this.#now() - lease.backAt >= ms(this.#runs.world.live_for);
    return isOver ? undefined : lease;
  }

  #hides(l: Letter): boolean {
    return this.#roles[l].isHolderHidden && this.#holding(l)?.session === OTHER_SESSION;
  }

  #nextEpoch(): bigint {
    const now = BigInt(this.#now()) * 1_000n;
    this.#lastEpoch = now > this.#lastEpoch ? now : this.#lastEpoch + 1n;
    return this.#lastEpoch;
  }

  #serve(call: Call, env: Env, rights: Rights, misses: (m: Stored) => boolean): string {
    const { verb, l, epoch } = call;
    const role = this.#roles[l];
    const { lease } = role;
    const holding = this.#holding(l);
    const now = this.#now();
    const sees = this.#sees(rights, l);
    const holderOf = (x: Lease): RoleLeaseHolder => ({
      session: x.session,
      client_instance_id: x.process,
      holder_state: this.#stateOf(x),
      last_seen: null,
      handed_back: x.handedBack,
    });
    switch (verb) {
      case "claim": {
        const answer = this.#claim(call, env, rights, holderOf);
        this.#say(() => `     claim ${l}: ${answer.result}`);
        return encodeRoleClaimAnswer(answer);
      }
      case "read":
        if (!sees && (holding === undefined || holding.session !== env.session)) {
          return encodeRoleLeaseRead({ result: "not_allowed" });
        }
        if (lease === undefined || this.#hides(l)) {
          return encodeRoleLeaseRead({ result: "no_lease" });
        }
        return encodeRoleLeaseRead({
          result: "lease",
          holder: holding === undefined ? null : holderOf(holding),
          holder_epoch: lease.epoch,
        });
      case "catchup":
        return encodeRoleCatchupAnswer(this.#page(call, env, rights, misses));
      case "release":
        if (lease === undefined) return encodeRoleEndAnswer({ result: "claim_again" });
        if (!isMine(lease, env, epoch)) return encodeRoleEndAnswer({ result: "superseded" });
        if (call.releases === "hand_back") {
          if (!lease.handedBack) lease.backAt = now;
          lease.handedBack = true;
        } else lease.released = true;
        return encodeRoleEndAnswer({ result: "done" });
      case "receipt":
      case "refuse": {
        if (lease === undefined) return encodeRoleEndAnswer({ result: "claim_again" });
        if (!isMine(lease, env, epoch)) return encodeRoleEndAnswer({ result: "superseded" });
        const stored = this.#copyIn(call);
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
    { l, claims, ifEpoch, previous }: Call,
    env: Env,
    rights: Rights,
    holderOf: (lease: Lease) => RoleLeaseHolder
  ): RoleClaimAnswer {
    const role = this.#roles[l];
    const lease = this.#holding(l);
    const now = this.#now();
    if (!this.#sees(rights, l)) return { result: "refused", reason: "not_allowed" };
    if (now < this.#claimsWaitUntil) {
      return { result: "unavailable", retry_after_ms: this.#claimsWaitUntil - now };
    }
    if (now < this.#ownNameUntil) {
      const holder: RoleLeaseHolder = {
        session: env.session,
        client_instance_id: env.process,
        holder_state: "live",
        last_seen: null,
        handed_back: false,
      };
      return { result: "refused", reason: "held_by_other", holder };
    }
    if (lease !== undefined) {
      const same = lease.process === env.process && lease.session === env.session;
      const last = lease.process === env.process && lease.session === previous;
      if (same && !lease.handedBack) {
        lease.rights = rights;
        return { result: "held", holder_epoch: lease.epoch };
      }
      const wins =
        claims === "hard"
          ? ifEpoch === undefined || ifEpoch === lease.epoch
          : last || !this.#lives(lease);
      if (!same && !wins) {
        const named = this.#hides(l) ? {} : { holder: holderOf(lease) };
        return { result: "refused", reason: "held_by_other", ...named };
      }
      const isBlind = claims === "hard" && ifEpoch === undefined;
      const isKept = lease.session === OTHER_SESSION && this.#lives(lease);
      if (isBlind && isKept && lease.at > role.forcedAt) {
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
            backAt: Number.NEGATIVE_INFINITY,
            at: now,
          };
    return { result: "held", holder_epoch: epoch };
  }

  #page(
    { l, epoch, after }: Call,
    env: Env,
    rights: Rights,
    misses: (m: Stored) => boolean
  ): RoleCatchupAnswer {
    const role = this.#roles[l];
    const { lease } = role;
    if (!this.#sees(rights, l)) return { result: "not_allowed" };
    if (lease === undefined) return { result: "claim_again" };
    if (!isMine(lease, env, epoch)) return { result: "superseded" };
    const copies: RoleMailCopy[] = [];
    let next = after;
    let more = false;
    let looked = 0;
    let isAsked = false;
    for (const m of role.mail) {
      if (m.ended || m.copy.seq <= after) continue;
      if (looked === this.#runs.world.page_looks_at) {
        more = true;
        break;
      }
      looked += 1;
      next = m.copy.seq;
      if (!this.#sees(rights, l, m)) continue;
      const isKnown = this.#brought.has(m.copy.copy) || this.#record.has(m.name);
      const isInWork = this.#isOpen(l, m.name) || this.#owedEnds.has(m.name);
      if (!isAsked && !isKnown && !isInWork) {
        isAsked = true;
        if (misses(m)) continue;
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
      place: placeOf(Number(m.copy.seq)),
      gapAt: undefined,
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

  #unreadable(l: Letter, copy: string): boolean {
    const { mail, told } = this.#roles[l];
    const m = mail.find((x) => x.copy.copy === copy);
    if (m?.kind !== "broken") {
      this.#fail("only what it may get", `the host hears that ${m?.name ?? copy} cannot be read`);
      return false;
    }
    if (told !== "held") {
      this.#fail("epoch", `the host hears of ${m.name}, and it was last told ${told} of role ${l}`);
    }
    const isKnown = this.#record.has(m.name);
    this.#say(() => `host hears that ${m.name} cannot be read`);
    this.#record.set(m.name, "handled");
    return isKnown;
  }

  #gap(
    lives: () => boolean,
    l: Letter,
    at: number,
    count: number,
    answer: (answer: Answer) => number
  ): boolean {
    const role = this.#roles[l];
    this.#say(() => `host gets a gap of ${l} with ${count}`);
    this.#judgeGap(l, at);
    const what = gapName(l, at);
    const known = role.gapsKnown.get(at);
    const before = [...role.open, ...role.underWay];
    const place = Math.max(behind(known?.bound ?? 0), ...before.map((call) => call.place | 1));
    if (known !== undefined && !known.came) {
      const earlier = before.filter(
        (call) => call.gapAt === undefined && this.#cameFirst(call.what, what)
      );
      known.bound = Math.max(known.bound, ...earlier.map((call) => call.place / 2));
      known.came = true;
    }
    return this.#host(lives, l, {
      what,
      place,
      gapAt: at,
      count,
      answer,
      mood: { takes: 1_000, off: 1 },
      decide: () => {
        role.gapsSaved.add(at);
        role.savedHere.add(at);
        return "handled";
      },
    });
  }

  #host(
    lives: () => boolean,
    l: Letter,
    given: Pick<HostCall, "what" | "place" | "gapAt" | "count" | "answer" | "mood" | "decide">
  ): boolean {
    const role = this.#roles[l];
    const at = this.#note("host", l);
    this.#nth += 1;
    const call: HostCall = {
      ...given,
      at,
      begun: role.begun,
      nth: this.#nth,
      off: false,
      arrived: false,
      endsAt: Number.NEGATIVE_INFINITY,
      swept: false,
    };
    if (role.open.length >= MOST_OPEN) {
      this.#fail("the limits", `${role.open.length + 1} calls of role ${l} are with the host`);
    }
    this.#judgeStart(l, call);
    if (this.#meets(at, "host_not_given")) {
      this.#say(() => `the host does not get ${call.what}`);
      this.#judgeTaken(l, call, "not now");
      return false;
    }
    role.unhanded.delete(call.what);
    const asked = this.#asked.get(call.what) ?? 0;
    if (asked >= call.mood.off && !this.#isRecorded(l, call)) this.#mayFail(lives, l, call, asked);
    role.open.push(call);
    this.#later(ms(this.#runs.world.arrives_after[l]), () => {
      if (lives() && role.open.includes(call)) this.#arrives(lives, l, call);
    });
    return true;
  }

  #mayFail(lives: () => boolean, l: Letter, call: HostCall, asked: number): void {
    const role = this.#roles[l];
    const own = call.mood;
    const { due } = call.at;
    const isDue = due?.fault.name === "host_fails" && this.#isDue(due);
    if (isDue) call.mood = { takes: FAILS_AFTER_MS, off: asked + 1, fails: true };
    const acts = () => {
      const isOpen = !isDue || role.open.includes(call);
      const isMet = lives() && isOpen && !call.swept && !this.#isPutOffNow(l, call);
      if (isDue && !isMet) call.mood = own;
      return isMet;
    };
    const after = ms(this.#runs.world.arrives_after[l]) + FAILS_AFTER_MS;
    this.#meetsAfter(call.at, ["host_fails"], after, acts);
  }

  #isPutOffNow(l: Letter, call: HostCall): boolean {
    const { open, worksUntil } = this.#roles[l];
    return open.some(({ what, mood, arrived, place, endsAt }) => {
      const isOff = (this.#asked.get(what) ?? 0) < mood.off && !this.#record.has(what);
      const at = mood.fails === true ? endsAt : worksUntil;
      return arrived && place < call.place && isOff && at === this.#now();
    });
  }

  #arrives(lives: () => boolean, l: Letter, call: HostCall): void {
    const role = this.#roles[l];
    call.arrived = true;
    if (call.count < role.back) this.#later(0, () => this.#putOff(lives, l, [call]));
    else if (this.#fails(call)) {
      call.endsAt = this.#now() + call.mood.takes;
      this.#later(call.mood.takes, () => {
        if (!lives() || call.mood.fails !== true) return;
        if (this.#isOpen(l, call.what)) {
          this.#asked.set(call.what, (this.#asked.get(call.what) ?? 0) + 1);
        }
        this.#putOff(lives, l, [call, ...this.#behind(l, call)]);
      });
    } else this.#work(lives, l);
  }

  #behind(l: Letter, call: HostCall): HostCall[] {
    return this.#roles[l].open.filter((x) => x.arrived && byPlace(x, call) > 0);
  }

  #row(l: Letter): HostCall[] {
    const { open, underWay } = this.#roles[l];
    const row = open
      .filter((call) => call.arrived && !underWay.some((x) => byPlace(x, call) < 0))
      .sort(byPlace);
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
    role.worksUntil = this.#now() + first.mood.takes;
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
    for (const call of open) {
      call.off = true;
      call.swept = true;
    }
    this.#answers(lives, l, open);
  }

  #answers(lives: () => boolean, l: Letter, calls: readonly HostCall[]): void {
    const role = this.#roles[l];
    for (const call of calls) {
      if (!this.#isRecorded(l, call) && this.#meets(call.at, "crash_before_record")) {
        this.#crash();
        return;
      }
      const isGap = call.gapAt !== undefined;
      let word: Answer = "not now";
      if (!call.off) word = call.decide();
      else if (!this.#record.has(call.what)) {
        if (!isGap) this.#waits.add(call.what);
        this.#untaken.add(call.what);
      }
      this.#say(() => `host answers ${call.what}: ${word}`);
      this.#decidedAt.set(call.what, this.#now());
      role.answers.push(`${isGap ? "gap" : call.what} ${word}`);
      if (this.#isRecorded(l, call) && this.#meets(call.at, "crash_after_record")) {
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

  #isRecorded(l: Letter, { what, gapAt }: HostCall): boolean {
    return this.#record.has(what) || (gapAt !== undefined && this.#roles[l].gapsSaved.has(gapAt));
  }

  #tell(lives: () => boolean, l: Letter, told: Told): void {
    const role = this.#roles[l];
    this.#say(() => `host is told: ${l} ${told}`);
    if (told === "newer") {
      this.#judgeNewer(l);
      return;
    }
    if (told === "no answer") {
      this.#judgeSilent(l);
      return;
    }
    this.#judgeTold(l, told);
    if (told !== "held") {
      const row = role.open.filter(({ arrived }) => arrived);
      if (this.#run.stuck !== `host ${l}`) this.#later(0, () => this.#putOff(lives, l, row));
    }
    role.told = told;
    role.toldAt = this.#now();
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
    const at = this.#note(kind);
    const isFirst = !this.#ended;
    this.#judgeBeat(end);
    this.#judgeBeatAgain(end, isFirst);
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
        if (word !== undefined && under === this.#reconnects) {
          if (word.result !== "unavailable") this.#beatOwed = false;
          else if (!end) {
            this.#beatNotUntil = this.#now() + Math.min(word.retry_after_ms, LONGEST_BEAT_WAIT_MS);
          }
        }
        answer(word);
      });
    const good = { result: end ? "ended" : "stands" } as const;
    const fault = at.due?.fault;
    switch (fault?.name) {
      case "request_lost":
        break;
      case "request_late":
        serve(ms(fault.after));
        break;
      case "request_twice":
        serve(half);
        serve(half + 1_000);
        reply(good, 2 * half);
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
      default:
        serve(half);
        reply(good, 2 * half);
    }
    this.#faces(lives, at, kind, 0);
  }

  #forget(): void {
    for (const l of LETTERS) Object.assign(this.#roles[l], newPresent(this.#now()));
    this.#goneAt = undefined;
    this.#stoppedOn = undefined;
    this.#beatNotUntil = 0;
    for (const known of [
      this.#waits,
      this.#untaken,
      this.#brought,
      this.#firstPages,
      this.#ready,
      this.#owedEnds,
      this.#decidedAt,
      this.#lastWent,
      this.#lastSent,
      this.#notUntil,
      this.#mayWait,
      this.#dead,
    ]) {
      known.clear();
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
      refusal: this.#runs.world.refusal,
    };
    for (const l of env.roles) {
      this.#roles[l].asked = "soft";
      this.#roles[l].heldSinceAsk = true;
    }
    this.#up = true;
    this.#upAt = this.#now();
    this.#stopping = false;
    this.#ended = false;
    this.#beaten = false;
    this.#say(() => `== ${env.process} starts in session ${env.session.slice(-2)}`);
    const outside = this.#outside(env);
    this.#wantsBeat();
    this.#client = this.#make(outside, env);
  }

  #step(step: Step): void {
    const { role: l } = step;
    if (step.do === "start" || step.do === "new_session") this.#comes(step.do);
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
    this.#comes(l === undefined ? step.do : `${step.do} ${l}`);
    if (l === undefined) this.#stepOfAll(step, client, now);
    else this.#stepOfRole(step, l, client, now);
  }

  #stepOfAll(step: Step, client: Client | undefined, now: number): void {
    switch (step.do) {
      case "lose_leases":
        for (const l of LETTERS) this.#roles[l].lease = undefined;
        this.#leasesLostUntil = now + ms(step.for);
        return;
      case "own_name":
        for (const l of LETTERS) this.#roles[l].lease = undefined;
        this.#ownNameUntil = now + ms(step.for);
        return;
      case "claims_wait":
        this.#claimsWaitUntil = now + ms(step.for);
        return;
      case "other_ends":
        this.#isOtherGone = true;
        return;
      case "stop":
        this.#stopping = true;
        this.#stoppedAt = now;
        this.#within = step.within === undefined ? undefined : ms(step.within);
        this.#stoppedOn = this.#up ? this.#standing() : undefined;
        for (const l of LETTERS) {
          this.#roles[l].isHeldAtStop = this.#roles[l].told === "held";
          this.#moves(l);
        }
        this.#judgeStop();
        if (this.#within !== undefined && client !== undefined) this.#isGoneAfter(this.#within);
        client?.stop(this.#within);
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
        this.#upAt = now;
        this.#beaten = false;
        this.#wantsBeat();
        this.#allMove();
        for (const l of LETTERS) {
          const role = this.#roles[l];
          role.barred = false;
          role.shut = false;
          role.refused = false;
          role.mayBar = false;
          role.mayHearAgain = true;
          role.toldToClaim = false;
          role.notAllowedAt = Number.NEGATIVE_INFINITY;
        }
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
        this.#isOtherGone = false;
        this.#later(1_000, () => {
          if (role.lease !== other || other.released) return;
          for (const m of role.mail) if (isGiven(m)) m.ended = true;
        });
        return;
      }
      case "hide_holder":
        role.isHolderHidden = true;
        return;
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
      case "hand_back":
        if (lease?.session === OTHER_SESSION && !lease.handedBack) {
          lease.handedBack = true;
          lease.backAt = now;
        }
        return;
      case "host_claim":
        this.#moves(l);
        this.#hostSpeaks(l);
        role.asks += 1;
        role.barred = false;
        role.refused = false;
        this.#hostAsks(l, step.by_force ? "hard" : "soft");
        role.wants = true;
        if (step.by_force) role.forcedAt = now;
        this.#judgeWish(l);
        client?.claim(l, step.by_force ?? false);
        return;
      case "host_release":
        this.#givesUp(l, false);
        client?.release(l);
        this.#gaveUp(l);
        return;
      case "host_hand_back":
        this.#givesUp(l, true);
        client?.handBack(l);
        this.#gaveUp(l);
        return;
      default:
        throw new Error(`no such step: ${step.do}`);
    }
  }

  #hostAsks(l: Letter, mode: RoleClaimMode): void {
    const role = this.#roles[l];
    role.asked = mode;
    role.askedAt = this.#now();
    role.askedOf = 0n;
    role.askSent = false;
    role.heldSinceAsk = role.told === "held" && !this.#dead.has(l + role.heard);
    role.lost = false;
    role.askUnclear = false;
    role.isSeenFree = false;
    role.unnamedAt = undefined;
    role.mayHearAgain = true;
    role.toldToClaim = false;
    role.keeps = false;
    role.keeperRead = false;
  }

  #hostSpeaks(l: Letter): void {
    const role = this.#roles[l];
    const now = this.#now();
    if (role.wordAt === now) role.twiceAt = now;
    role.wordAt = now;
    role.isUp = false;
  }

  #gaveUp(l: Letter): void {
    this.#roles[l].isUp = !this.#roles[l].wants;
  }

  #givesUp(l: Letter, handsBack: boolean): void {
    this.#moves(l);
    this.#hostSpeaks(l);
    const role = this.#roles[l];
    if (handsBack) {
      role.asks += 1;
      role.barred = false;
      role.shut = false;
      role.refused = false;
    }
    if (role.wants) {
      role.wants = false;
      role.gaveUpAt = this.#now();
    }
    role.handsBack = handsBack;
    role.modeAt = this.#now();
    role.told = undefined;
    role.asked = undefined;
    role.lost = false;
    role.askUnclear = false;
    role.ownNameSince = undefined;
    const claim = keyOf("claim", l);
    if (!role.unanswered.has(claim)) role.owed.delete(claim);
    this.#judgeGoes(l);
  }

  #judgeStop(): void {
    const out = this.#out;
    const connection = this.#connection;
    const stands = this.#up;
    const within = this.#bound + SOON_MS;
    this.#later(within, () => {
      if (out !== this.#out || this.#ended || !stands || connection !== this.#connection) return;
      this.#fail("the end", `no end has gone out ${within} ms after the program was told to end`);
    });
  }

  #isGoneAfter(within: number): void {
    const out = this.#out;
    const connection = this.#connection;
    const stands = this.#up;
    this.#goneAt = this.#now() + within;
    this.#later(within, () => {
      if (out !== this.#out) return;
      if (!this.#ended && stands && connection === this.#connection) {
        this.#fail("the end", `the program is gone after ${within} ms, and no end went out`);
      }
      this.#say(() => "== the program is gone");
      this.#halt();
    });
  }

  #otherLease(session: string, process: string, at: number): Lease {
    const epoch = this.#nextEpoch();
    return {
      session,
      process,
      epoch,
      rights: "full",
      released: false,
      handedBack: false,
      backAt: Number.NEGATIVE_INFINITY,
      at,
    };
  }

  #judgeCall(call: Call, env: Env, rights: Rights): void {
    const { verb, l, epoch, key } = call;
    const role = this.#roles[l];
    const now = this.#now();
    const repeats = role.unanswered.has(key);
    if (epoch > role.heard && epoch === role.mayHear) this.#hears(l, epoch);
    this.#judgeStates(call, env, rights);
    const m = this.#copyIn(call);
    if (m !== undefined) {
      this.#owedEnds.set(m.name, epoch);
      const decidedAt = this.#decidedAt.get(m.name) ?? now;
      if (role.otherAt > decidedAt) {
        this.#fail(
          "epoch",
          `a ${verb} of ${m.name} goes out, and somebody else has had role ${l} since the host answered it`
        );
      }
    }
    if (epoch !== 0n && this.#dead.has(l + epoch)) {
      this.#fail("epoch", `a ${verb} of ${l} goes out for an epoch that was answered superseded`);
    }
    if (this.#ended) this.#fail("the end", `a ${verb} of ${l} goes out after the last heartbeat`);
    const causes = verb === "claim" ? role.asks : role.causes;
    if (verb === "claim") this.#judgeClaim(call, repeats);
    else if (verb === "release") this.#judgeRelease(call, repeats);
    else if (verb === "catchup") this.#judgeCatchup(call);
    if (asksWho(verb)) {
      role.unnamedAt = undefined;
      const { holdOpen } = role;
      const isBeside = this.#goesBeside(l, verb);
      const isLeft = this.#leavesItsPlace(l, verb);
      const releaseSince = role.began.get(keyOf("release", l));
      const isLookBeside = verb === "read" && holdOpen?.body === "release" && (isBeside || isLeft);
      if (isLookBeside && role.besideFrom !== releaseSince) {
        role.began.delete(key);
        role.besideFrom = releaseSince;
      }
      const isOpen = holdOpen !== undefined && now - holdOpen.at < FIRST_WAIT_MS;
      if (isOpen && !isBeside && !isLeft) {
        this.#fail(
          "one at a time",
          `a ${verb} of ${l} goes out while a ${holdOpen.body} has no answer`
        );
      }
      if (this.#up && !(isBeside && this.#stopping && holdOpen?.body !== "read")) {
        role.holdOpen = { at: now, rights: this.#underRights(), body: verb };
      }
    }
    const until = this.#notUntil.get(key) ?? 0;
    if (now < until) {
      this.#fail(
        "no spin",
        `a ${verb} of ${l} goes again ${until - now} ms before the wait that the service named`
      );
    }
    this.#spin(verb + call.body, `${verb} of ${l}`, causes, role.twiceAt === now);
  }

  #copyIn({ l, copy }: Call): Stored | undefined {
    return this.#roles[l].mail.find((m) => m.copy.copy === copy);
  }

  #goesBeside(l: Letter, verb: Verb): boolean {
    const { holdOpen, mayReadAt, notAllowedAt, readAt } = this.#roles[l];
    if (holdOpen === undefined || verb === "claim") return false;
    if (this.#stopping) return true;
    if (verb !== "read") return false;
    const now = this.#now();
    const isRefused = notAllowedAt !== Number.NEGATIVE_INFINITY && holdOpen.body !== "read";
    if (isRefused && (now - notAllowedAt < FIRST_WAIT_MS || readAt <= notAllowedAt)) return true;
    return now - mayReadAt < FIRST_WAIT_MS && holdOpen.at < mayReadAt;
  }

  #leavesItsPlace(l: Letter, verb: Verb): boolean {
    const { holdOpen, began, askedAt, claimDueAt } = this.#roles[l];
    if (holdOpen === undefined) return false;
    const { body, at } = holdOpen;
    const isNewClaim = body === "claim" && Math.max(askedAt, claimDueAt) > at;
    const leaves = verb === "claim" ? body === "read" || isNewClaim : verb !== body;
    const since = began.get(keyOf(body, l)) ?? this.#now();
    return leaves && this.#now() - since >= FIRST_WAIT_MS;
  }

  #judgeStates(call: Call, env: Env, rights: Rights): void {
    const what = "what a call states";
    const { verb, l, process, previous, copy, seq, reason } = call;
    if (rights !== this.#rights) {
      this.#fail(
        what,
        `a ${verb} of ${l} states the rights ${rights}, and the present ones are ${this.#rights}`
      );
    }
    const isOurs = previous === undefined || previous === env.previous;
    if (verb === "claim" && (process !== env.process || !isOurs)) {
      this.#fail(
        what,
        `a claim of ${l} names the process ${process} and the session before it ${previous}, and they are ${env.process} and ${env.previous}`
      );
    }
    if (copy !== "" && this.#copyIn(call)?.copy.seq !== seq) {
      this.#fail(
        what,
        `a ${verb} of ${l} names copy ${copy} with the seq ${seq}, and no page has given that`
      );
    }
    const refused = verb === "refuse" ? this.#copyIn(call)?.name : undefined;
    const { refusal } = this.#runs.world;
    const isOther = reason !== refusal && reason !== "host_refused";
    if (refused !== undefined && this.#record.get(refused) === "never" && isOther) {
      this.#fail(
        what,
        `the refusal of ${refused} gives the reason "${reason}", and the host gave "${refusal}"`
      );
    }
  }

  #judgeClaim({ l, key, claims, ifEpoch }: Call, repeats: boolean): void {
    const role = this.#roles[l];
    const isSince = (this.#lastSent.get(key) ?? 0) >= role.wordAt;
    if (!this.#beaten) {
      this.#fail(
        "heartbeat first",
        `a claim of ${l} goes out before the first heartbeat of its connection`
      );
    }
    if (this.#stopping) {
      this.#fail("the end", `a claim of ${l} goes out after the program was told to end`);
    }
    const isBlind = claims === "hard" && ifEpoch === undefined;
    if (isBlind && role.unnamedAt === undefined) {
      this.#fail(
        "epoch",
        `a claim of ${l} goes by force without an epoch, and no refusal without a name comes just before it`
      );
    }
    if (isBlind) role.forcedBlindAt = this.#now();
    const repeatsForce = repeats && role.claimed === "hard" && isSince;
    if (claims === "hard" && role.asked !== "hard" && !repeatsForce) {
      this.#fail("epoch", `a claim of ${l} goes out by force, and the host has not asked for that`);
    }
    if (!repeats) {
      if (role.lost) {
        this.#fail(
          "epoch",
          `a claim of ${l} goes out, the host was told that the role is lost, and has not asked for it again`
        );
      }
      if (!role.wants && role.twiceAt !== this.#now()) {
        this.#fail("the end", `a claim of ${l} goes out, and the host does not want the role`);
      }
      const isRetry = role.isClaimToldToWait;
      if (role.toldToClaim && role.askSent && !isRetry) {
        const since = this.#now() - role.claimedAsToldAt;
        if (since < FIRST_WAIT_MS) {
          this.#fail(
            "no spin",
            `a claim of ${l} follows a claim_again, a no_lease or a refusal in the own name ${since} ms after the last such claim`
          );
        }
        role.claimedAsToldAt = this.#now();
      }
      if (!isRetry) role.toldToClaim = false;
      if (role.barred) {
        this.#fail(
          "only what it may get",
          `a claim of ${l} goes out after a not_allowed for the present rights`
        );
      }
    }
    if (role.asked !== "hard" || claims === "hard" || role.isSeenFree) role.askSent = true;
    if (claims === "hard" && role.askedOf > 0n && ifEpoch !== role.askedOf) {
      this.#fail("epoch", `a claim of ${l} by force names another epoch than the try before it`);
    }
    if (claims === "hard") role.askedOf = ifEpoch ?? 0n;
    role.claimed = claims;
    role.isClaimToldToWait = false;
    role.causes += 1;
  }

  #judgeCatchup({ l, epoch, after }: Call): void {
    const role = this.#roles[l];
    const now = this.#now();
    const mark = String(epoch);
    if (after === 0n) {
      this.#readsAnew(l);
      role.readIn = this.#inConnection();
    }
    const left = role.mail.find(
      (m) => role.unhanded.has(m.name) && m.copy.seq <= after && this.#isToCome(l, m)
    );
    if (left !== undefined) {
      this.#fail(
        "the limits",
        `the next page of ${l}'s mail is read, and the host has not had ${left.name} of the page before`
      );
    }
    const { mailOpen, modeAt } = role;
    const isOpen = mailOpen !== undefined && now - mailOpen.at < FIRST_WAIT_MS;
    if (isOpen && mailOpen.mark === mark && modeAt <= mailOpen.at) {
      this.#fail("one at a time", `a second read of ${l}'s mail goes out while one has no answer`);
    }
    if (this.#up) role.mailOpen = { at: now, rights: this.#underRights(), mark };
    if (!role.wants && role.twiceAt !== now) {
      this.#fail("the end", `a read of ${l}'s mail goes out after the host has given the role up`);
    }
    if (role.barred) {
      this.#fail(
        "only what it may get",
        `a read of ${l}'s mail goes out after a not_allowed for the present rights`
      );
    }
  }

  #judgeRelease({ l, epoch, releases }: Call, repeats: boolean): void {
    const role = this.#roles[l];
    const isPresent = epoch === role.heard && !role.barred;
    const isAgain = role.goes === epoch && (repeats || role.gone !== epoch);
    const since = this.#now() - role.gaveUpAt;
    const left = this.#leftOpen(l);
    if (left !== undefined && since < this.#bound && isPresent && !isAgain && !role.noLease) {
      this.#fail(
        "the end",
        `role ${l} is released ${since} ms after the host gave it up, while ${left} is open`
      );
    }
    const unsent = this.#unsent(l, epoch);
    if (unsent !== undefined && isPresent) {
      this.#fail(
        "the end",
        `role ${l} is released, and no receipt or refusal of ${unsent} went out for the epoch that goes`
      );
    }
    const isUnknown = role.gone === epoch || (role.wants && !role.shut);
    const isEither =
      role.twiceAt === this.#now() ||
      (role.barred && !role.wants && role.handsBack) ||
      (!isAgain && isUnknown);
    const word = isEither ? releases : wordOf(role, isAgain);
    if (releases !== word) {
      this.#fail(
        "the end",
        isAgain
          ? `the release of ${l} goes again as ${releases}, and it should as ${word}`
          : `role ${l} goes by ${releases}, and it should by ${word}`
      );
    }
    if (this.#stopping && role.wants && !role.lost) {
      this.#fail("the end", `role ${l} is released at the program's end`);
    }
    role.goes = epoch;
    role.goesBy = releases;
    role.goesAt = this.#now();
  }

  #unsent(l: Letter, epoch: bigint): string | undefined {
    return this.#roles[l].mail.find((m) => {
      const last = this.#owedEnds.get(m.name);
      if (last === undefined || last === epoch || m.ended) return false;
      return !this.#isOpen(l, m.name) && !this.#waitsFor(l, m.copy.copy);
    })?.name;
  }

  #judgeResent(l: Letter): void {
    const role = this.#roles[l];
    const connection = this.#inConnection();
    const upAt = this.#upAt;
    const open = [...role.unanswered.values()];
    const look = (): void => {
      if (!this.#up || this.#ended || connection !== this.#inConnection()) return;
      const goesOn = (key: string) =>
        (this.#lastSent.get(key) ?? 0) >= upAt || this.#now() < (this.#mayWait.get(key) ?? 0);
      let who: Verb | undefined;
      for (const { verb, key, copy } of open) {
        if (!role.unanswered.has(key) || goesOn(key)) continue;
        if (this.#stopping && (verb === "claim" || verb === "read")) continue;
        if (verb === "claim" && (!role.wants || role.refused || role.lost || role.askUnclear)) {
          continue;
        }
        const isAsked = role.told === "held" || role.asked !== undefined;
        if (verb === "read" && (this.#rightsAt === upAt || !isAsked)) continue;
        if (asksWho(verb)) who = verb;
        if (asksWho(verb) || verb === "catchup" || !this.#isWorked(l)) continue;
        if (!role.mail.some((m) => m.copy.copy === copy && this.#owedEnds.has(m.name))) continue;
        this.#fail(
          "again at once",
          `a ${verb} of ${l} had no answer when the connection broke, and has not gone again ${SOON_MS} ms after it stands`
        );
      }
      const asks = (["claim", "read", "release"] as const).some((verb) => goesOn(keyOf(verb, l)));
      if (who === undefined || asks) return;
      if (who === "release" && this.#endsFirst(l)) {
        this.#later(SOON_MS, look);
        return;
      }
      this.#fail(
        "again at once",
        `nothing asks for role ${l} ${SOON_MS} ms after the connection stands, and a ${who} had no answer when it broke`
      );
    };
    this.#later(SOON_MS + 1, look);
  }

  #asksStill(l: Letter): boolean {
    return (["claim", "read"] as const).some(
      (verb) => this.#hasNoAnswer(l, verb, LONGEST_WAIT_MS) || this.#mayRest(l, verb)
    );
  }

  #releaseWaits(l: Letter): boolean {
    const isClaiming = this.#hasNoAnswer(l, "claim", LONGEST_WAIT_MS) || this.#mayRest(l, "claim");
    const { unanswered, owed } = this.#roles[l];
    const read = keyOf("read", l);
    const since = owed.get(read) ?? this.#now();
    return isClaiming || (unanswered.has(read) && this.#now() - since < FIRST_WAIT_MS);
  }

  #hasNoAnswer(l: Letter, verb: Verb, atMost: number): boolean {
    const key = keyOf(verb, l);
    const sentAt = this.#lastSent.get(key) ?? Number.NEGATIVE_INFINITY;
    return this.#roles[l].unanswered.has(key) && this.#now() - sentAt < atMost;
  }

  #mayRest(l: Letter, verb: Verb): boolean {
    return this.#now() < (this.#mayWait.get(keyOf(verb, l)) ?? 0);
  }

  #endsFirst(l: Letter): boolean {
    const role = this.#roles[l];
    if (this.#upAt <= role.modeAt) return false;
    return role.mail.some(({ copy }) =>
      (["receipt", "refuse"] as const).some((verb) => {
        const at = this.#lastSent.get(keyOf(verb, l, copy.copy)) ?? Number.NEGATIVE_INFINITY;
        return at >= this.#upAt && this.#now() - at < FIRST_WAIT_MS + SOON_MS;
      })
    );
  }

  #judgeGoes(l: Letter): void {
    const role = this.#roles[l];
    const { modeAt, heard } = role;
    const out = this.#out;
    const look = (): void => {
      const isPast = out !== this.#out || modeAt !== role.modeAt || heard !== role.heard;
      if (isPast || role.wants || this.#stopping || role.goes === heard) return;
      if (!this.#holdsNow(l) || role.lease?.epoch !== heard) return;
      const isNew = this.#now() - this.#upAt < SOON_MS;
      const waits = this.#now() < (this.#mayWait.get(keyOf("release", l)) ?? 0);
      const isBusy = isNew || waits || this.#releaseWaits(l) || this.#endsFirst(l);
      if (!this.#up || !this.#beaten || isBusy) {
        this.#later(SOON_MS, look);
        return;
      }
      this.#fail(
        "the end",
        `role ${l} is still held ${this.#now() - modeAt} ms after the host gave it up, and no release has gone out`
      );
    };
    this.#later(this.#bound + SOON_MS, look);
  }

  #readsAnew(l: Letter): void {
    for (const m of this.#roles[l].mail) this.#ready.delete(m.copy.copy);
  }

  #waitsFor(l: Letter, copy: string): boolean {
    return (["receipt", "refuse"] as const).some(
      (verb) => this.#now() < (this.#mayWait.get(keyOf(verb, l, copy)) ?? 0)
    );
  }

  #judgeBeat(end: boolean): void {
    const now = this.#now();
    if (this.#ended && !end) this.#fail("the end", "a heartbeat goes out after the last one");
    if (end && !this.#ended) this.#beats = [];
    this.#ended ||= end;
    const isFirst = !this.#beaten;
    this.#beaten = true;
    this.#lastBeatAt = now;
    this.#beatSent += 1;
    for (const l of LETTERS) {
      this.#roles[l].asks += 1;
      this.#roles[l].causes += 1;
      if (!isFirst) continue;
      this.#judgeReadAgain(l);
      this.#judgeResent(l);
    }
    if (this.#reconnects !== this.#beatCause) {
      this.#beats = [];
      this.#beatCause = this.#reconnects;
    }
    if (!end && now < this.#beatNotUntil) {
      this.#fail(
        "heartbeat again",
        `a heartbeat goes again ${this.#beatNotUntil - now} ms before the wait that the service named`
      );
    }
    this.#beatNotUntil = 0;
    this.#beats = [...this.#beats.slice(-2), now];
    if (this.#beats.length === 3 && now - (this.#beats[0] ?? 0) < PAUSE_MS) {
      this.#fail("no spin", `three heartbeats go out within ${PAUSE_MS} ms`);
    }
  }

  #judgeBeatAgain(end: boolean, isFirst: boolean): void {
    this.#beatOwed = true;
    if (!this.#up || (end && (!isFirst || this.#standing() !== this.#stoppedOn))) return;
    if (!end) this.#wantsBeat();
    const left = this.#goneAt === undefined ? END_AGAIN_MS : this.#goneAt - this.#now() - 1;
    const within = end ? left : BEAT_AGAIN_MS;
    const out = this.#out;
    const standing = this.#standing();
    const sent = this.#beatSent;
    this.#later(within, () => {
      if (out !== this.#out || standing !== this.#standing() || !this.#beatOwed) return;
      if (sent !== this.#beatSent || (!end && this.#stopping)) return;
      const what = end ? "end" : "heartbeat";
      this.#fail(
        "heartbeat again",
        `the ${what} without an answer has not gone again after ${within} ms`
      );
    });
  }

  #wantsBeat(): void {
    const out = this.#out;
    const connection = this.#connection;
    const sent = this.#beatSent;
    this.#later(BEAT_EVERY_MS, () => {
      if (out !== this.#out || connection !== this.#connection || !this.#up) return;
      if (sent !== this.#beatSent || this.#stopping) return;
      this.#fail("heartbeat again", `no heartbeat has gone out for ${BEAT_EVERY_MS} ms`);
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
      if ((this.#mayWait.get(keyOf("catchup", l)) ?? 0) > this.#now()) return;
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
    this.#clock.setTimer(SOON_MS + 1, () => {
      if (this.#over || this.#roles[l].due.get(what) !== since || !this.#isWorked(l)) return;
      if (!this.#dueNow(l).includes(what)) return;
      this.#fail("each on its own", `${what} has waited for ${SOON_MS} ms`);
    });
  }

  #dueNow(l: Letter): string[] {
    const role = this.#roles[l];
    const due: string[] = [];
    if (this.#ended) return due;
    if (this.#stopping && this.#now() - this.#stoppedAt > this.#bound) return due;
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

  #spin(key: string, what: string, causes: number, isTwice: boolean): void {
    const now = this.#now();
    const last = this.#lastWent.get(key);
    const moved = isTwice ? causes - 1 : causes;
    let used = last?.seen ?? 0;
    const isLastLook = this.#stopping && key.startsWith("read") && this.#within !== undefined;
    const least = isLastLook ? Math.min(PAUSE_MS, (this.#within ?? 0) / 4) : PAUSE_MS;
    if (last !== undefined && now - last.at < least) {
      if (last.used === causes) {
        this.#later(1, () => {
          if (this.#lastBeatAt >= now) return;
          this.#fail(
            "no spin",
            `the same ${what} went again after ${now - last.at} ms, and nothing had moved`
          );
        });
      }
      used = moved;
    }
    this.#lastWent.set(key, { at: now, used, seen: moved });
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
      role.reading = UNREAD;
      role.causes += 1;
      role.asks += 1;
    }
  }

  #judgeAnswer(
    call: Call,
    env: Env,
    under: string,
    answer: RoleAnswer | undefined,
    sentAt: number
  ): void {
    const { verb, l, key, epoch, copy } = call;
    const role = this.#roles[l];
    const now = this.#now();
    const newest = this.#lastSent.get(key) === sentAt;
    const isEnd = verb === "receipt" || verb === "refuse";
    const isPresent = under === this.#underRights();
    const isUnavailable = answer?.result === "unavailable";
    const isHeldByOther = answer?.result === "refused" && answer.reason === "held_by_other";
    const refusedBy = isHeldByOther ? answer.holder : undefined;
    const isInOwnName = role.wants && isUs(env, refusedBy);
    if (isInOwnName && newest) this.#standsInOwnName(l, key);
    if (newest && answer !== undefined) {
      role.unanswered.delete(key);
      role.unheardSince.delete(key);
      if (!isUnavailable) role.began.delete(key);
      if (!isUnavailable && answer.result !== "claim_again" && !isInOwnName) {
        const since = role.owed.get(key);
        if (since !== undefined && verb === "catchup" && role.pushedAt > since) this.#moves(l);
        role.owed.delete(key);
      }
    }
    if (asksWho(verb) && role.holdOpen?.rights === under) role.holdOpen = undefined;
    if (
      verb === "catchup" &&
      role.mailOpen?.rights === under &&
      role.mailOpen.mark === String(epoch) &&
      (newest || sentAt >= role.modeAt || role.mailOpen.at < role.modeAt)
    ) {
      role.mailOpen = undefined;
    }
    if (verb === "release" && !isUnavailable) {
      if (answer !== undefined) role.gone = epoch;
      this.#settled(l);
    }
    const stands = newest && isPresent;
    const m = isEnd ? this.#copyIn(call) : undefined;
    const isOver =
      (verb === "catchup" &&
        (epoch !== role.heard || role.noLease || role.gaveUpAt > (this.#lastSent.get(key) ?? 0))) ||
      (isEnd && (m === undefined || !this.#owedEnds.has(m.name)));
    const counts = stands && !isOver;
    if (
      answer?.result === "not_allowed" ||
      (answer?.result === "refused" && answer.reason === "not_allowed")
    ) {
      role.barred ||= counts && verb !== "read";
      role.shut ||= role.barred;
      if (stands) {
        if (role.wants && !role.refused && verb !== "read") this.#judgeLook(l);
        role.refused = true;
        role.asked = undefined;
        role.askUnclear = false;
      }
      if (isPresent) {
        if (!role.mayBar && verb !== "read") this.#moves(l);
        role.mayBar = true;
        role.notAllowedAt = now;
      }
    }
    const isOfWish = role.askSent && role.asked !== undefined;
    if (isHeldByOther) role.lostAgain ||= isOfWish;
    const saysWho = verb === "read" || verb === "claim";
    if (saysWho && answer !== undefined && !isUnavailable) role.whoAt = now;
    if (verb === "read" && answer !== undefined && !isUnavailable && isPresent) role.readAt = now;
    this.#judgeHolder(call, env, answer, stands);
    if (
      verb === "read" &&
      stands &&
      (answer?.result === "lease" || answer?.result === "no_lease")
    ) {
      role.isSeenFree = sentAt >= role.askedAt && (answer.result === "no_lease" || !answer.holder);
    }
    const isUnnamed =
      isHeldByOther && !refusedBy && role.asked === "hard" && call.claims === "soft";
    const isLeftOpen = isHeldByOther && (isInOwnName || role.yields || isUnnamed);
    if (isHeldByOther && stands && isOfWish && !isInOwnName) {
      if (isUnnamed) this.#wantsForce(l, sentAt);
      else this.#judgeRefused(l, env, refusedBy);
      if (isLeftOpen) role.heldSinceAsk = false;
      if (isLeftOpen && call.claims === "hard") {
        role.asked = "soft";
        role.askSent = false;
      }
    }
    if (
      verb === "claim" &&
      newest &&
      role.askSent &&
      !isLeftOpen &&
      (answer?.result === "held" || answer?.result === "refused")
    ) {
      if (stands) {
        role.asked = undefined;
        role.askUnclear = false;
        role.lost ||= answer.result === "refused" && role.told === "lost";
      } else if (role.asked !== undefined) {
        role.heldSinceAsk = true;
        role.askUnclear ||= role.told === "lost";
      }
    }
    if (stands && answer?.result === "refused") this.#wantsWord(l);
    const isNoLease = answer?.result === "no_lease";
    const isToClaim = isNoLease || isInOwnName || answer?.result === "claim_again";
    if (isToClaim && now - role.claimedAgainAt >= MINUTE_MS) {
      role.asks += 1;
      role.claimedAgainAt = now;
    }
    role.unsure ||= isNoLease;
    if (newest && isToClaim && (verb !== "catchup" || epoch === role.heard)) {
      role.toldToClaim ||= sentAt >= role.askedAt;
      role.claimDueAt = now;
    }
    switch (answer?.result) {
      case "held":
        if (!newest) {
          if (answer.holder_epoch > role.heard) role.mayHear = answer.holder_epoch;
          break;
        }
        if ((this.#lastSent.get(key) ?? 0) > role.goesAt) {
          role.goes = 0n;
          role.gone = 0n;
        }
        this.#hears(l, answer.holder_epoch);
        break;
      case "page":
        if (answer.gap_at !== null) {
          role.gapsGiven.add(answer.gap_at);
          if (counts) role.gapsDue.add(answer.gap_at);
        }
        if (answer.next > call.after) {
          role.steppedAt = now;
          this.#moves(l);
        }
        if (epoch !== role.heard || !isPresent || role.gaveUpAt > sentAt) break;
        this.#takesPage(l, Number(call.after), answer);
        if (counts) this.#owesPage(l, call.after, answer.copies);
        for (const c of answer.copies) {
          this.#brought.set(c.copy, [...(this.#brought.get(c.copy) ?? []), c]);
          if (counts) this.#ready.add(c.copy);
        }
        break;
      case "superseded":
        this.#judgeLoss(call, stands, counts);
        break;
      case "unavailable":
        if (counts) this.#notUntil.set(key, now + answer.retry_after_ms);
        role.keeps ||= stands && verb === "claim" && role.keeperRead;
        role.isClaimToldToWait ||= stands && verb === "claim";
        this.#mayWait.set(key, now + Math.max(answer.retry_after_ms, 1_000) * LONGER);
        break;
      case "claim_again":
        role.noLease ||= epoch === role.heard;
        if (!role.wants) this.#settled(l, copy);
        break;
      case "done":
        role.steppedAt = now;
        this.#moves(l);
        this.#settled(l, copy);
        break;
    }
    const word = answer?.result ?? "an answer that cannot be read";
    this.#say(() => `     ${verb} ${l}: ${word}`);
    this.#comes(`${verb} ${l}: ${word}`);
  }

  #takesPage(l: Letter, after: number, { next, more, gap_at, copies }: Page): void {
    const role = this.#roles[l];
    this.#pages += 1;
    const brings = role.mail.filter((m) => copies.some(({ copy }) => copy === m.copy.copy));
    const names = brings.map(({ name }) => name);
    if (gap_at !== null) {
      names.push(gapName(l, gap_at));
      if (!role.gapsKnown.has(gap_at)) {
        role.gapsKnown.set(gap_at, { after, bound: after, came: false });
      }
    }
    for (const name of names) {
      if (!this.#firstPages.has(name)) this.#firstPages.set(name, this.#pages);
    }
    const { reached, isOver } = role.reading;
    if (after > reached) return;
    role.reading = { reached: Math.max(reached, Number(next)), isOver: isOver || !more };
  }

  #cameFirst(what: string, other: string): boolean {
    return (this.#firstPages.get(what) ?? 0) < (this.#firstPages.get(other) ?? 0);
  }

  #owesPage(l: Letter, after: bigint, copies: readonly RoleMailCopy[]): void {
    const { unhanded, mail } = this.#roles[l];
    if (after === 0n) unhanded.clear();
    for (const { name, copy } of mail) {
      if (!copies.some((c) => c.copy === copy.copy)) continue;
      if (!this.#isOpen(l, name) && !this.#untaken.has(name)) unhanded.add(name);
    }
  }

  #judgeLoss({ verb, key, l, epoch, copy }: Call, stands: boolean, counts: boolean): void {
    const role = this.#roles[l];
    if (epoch === role.heard) {
      const isFirst = role.supersededOf !== epoch;
      if (isFirst) {
        role.supersededOf = epoch;
        role.supersededAt = this.#now();
        this.#moves(l);
      }
      const hasLooked = (this.#lastSent.get(keyOf("read", l)) ?? 0) >= role.supersededAt;
      if (isFirst || !hasLooked) role.mayReadAt = this.#now();
    }
    role.mayLose = true;
    const isGivenUpRead = verb === "catchup" && role.gaveUpAt > (this.#lastSent.get(key) ?? 0);
    if (stands && !isGivenUpRead) this.#dead.add(l + epoch);
    this.#settled(l, epoch === role.heard ? "" : copy);
    if (epoch !== role.heard || !counts || role.noLease) return;
    this.#forgetPages(l);
    this.#judgeAsksWho(l);
    const out = this.#out;
    const at = this.#now();
    this.#later(LOST_WITHIN_MS, () => {
      if (out !== this.#out || epoch !== role.heard || role.told !== "held") return;
      if (role.ownAt >= at) return;
      this.#fail("epoch", `5 seconds after a superseded, the host still takes role ${l} for held`);
    });
  }

  #judgeLook(l: Letter): void {
    const role = this.#roles[l];
    const connection = this.#inConnection();
    const at = this.#now();
    const look = (): void => {
      if (connection !== this.#inConnection() || !this.#up || this.#stopping) return;
      const read = keyOf("read", l);
      const hasLooked = role.unanswered.has(read) || (this.#lastSent.get(read) ?? 0) >= at;
      if (hasLooked || !role.refused || this.#mayRest(l, "read")) return;
      const isBusy = (verb: Verb) => this.#hasNoAnswer(l, verb, FIRST_WAIT_MS + PAUSE_MS);
      if (isBusy("claim") || isBusy("release")) {
        this.#later(SOON_MS, look);
        return;
      }
      this.#fail(
        "epoch",
        `a call of role ${l} was answered not_allowed, and nothing has asked who holds it for ${this.#now() - at} ms`
      );
    };
    this.#later(SOON_MS + 1, look);
  }

  #judgeAsksWho(l: Letter): void {
    const role = this.#roles[l];
    const { supersededAt, heard } = role;
    const connection = this.#inConnection();
    const hasAsked = (verb: Verb): boolean => {
      const key = keyOf(verb, l);
      if ((this.#lastSent.get(key) ?? 0) >= supersededAt) return true;
      if (verb === "claim" && role.claimed !== "hard") return false;
      return role.unanswered.has(key) || this.#now() < (this.#mayWait.get(key) ?? 0);
    };
    this.#later(SOON_MS + 1, () => {
      if (connection !== this.#inConnection() || !this.#up || this.#stopping) return;
      if (!role.wants || role.barred || role.heard !== heard || role.told !== "held") return;
      if ((["read", "release", "claim"] as const).some(hasAsked)) return;
      this.#fail(
        "epoch",
        `a call of role ${l} was answered superseded, and ${SOON_MS} ms later nothing has asked who holds it`
      );
    });
  }

  #hears(l: Letter, epoch: bigint): void {
    const role = this.#roles[l];
    role.namedAt = this.#now();
    role.ownNameSince = undefined;
    if (epoch === role.heard) return;
    role.heard = epoch;
    role.newerTold = 0;
    role.mayLose = false;
    role.mayPend = false;
    role.noLease = false;
    role.unsure = false;
    role.toldToClaim = false;
    role.steppedAt = this.#now();
    this.#forgetPages(l);
    this.#moves(l);
  }

  #judgeHolder(
    { l, key, claims }: Call,
    env: Env,
    answer: RoleAnswer | undefined,
    stands: boolean
  ): void {
    const isRefused = answer?.result === "refused" && answer.reason === "held_by_other";
    if (answer?.result !== "lease" && !isRefused) return;
    const role = this.#roles[l];
    const holder = answer.holder ?? undefined;
    const isOurs = isUs(env, holder);
    const isElsewhere = holder !== undefined && holder.session !== env.session;
    const isLive = holder?.holder_state === "live";
    const isWithoutEpoch = role.asked === "hard" && role.askedOf === 0n && role.isSeenFree;
    const isLeftSoft = stands && isWithoutEpoch && holder !== undefined && !isOurs;
    if (isLeftSoft) role.asked = "soft";
    if (isRefused || holder !== undefined) role.namedAt = this.#now();
    const hasHandedBack = isElsewhere && isLive && holder.handed_back;
    role.isGivenUp = isRefused && claims === "soft" && hasHandedBack;
    const canYield = !isRefused || role.isGivenUp || claims === "hard";
    role.yields = isElsewhere && !keepsRole(env, holder) && canYield;
    role.mayPend ||= role.isGivenUp && !role.lost;
    if (stands && answer.result === "lease") {
      const isKept = keepsRole(env, holder);
      this.#judgeKeeper(l, key, isKept, answer.holder_epoch);
      role.keeps ||= isLeftSoft && isKept && !this.#hasNoAnswer(l, "claim", FIRST_WAIT_MS);
    }
    const isOlder = answer.result === "lease" && answer.holder_epoch <= role.heard;
    if (stands && holder !== undefined && !isOurs && !isOlder) role.otherAt = this.#now();
    if (stands && holder !== undefined && !isOurs) {
      role.ownNameSince = undefined;
      if (!isElsewhere || hasHandedBack) role.waitsSince = this.#now();
    }
    if (holder?.session !== env.session) {
      role.mayLose = true;
      role.named = holder?.session;
      role.lostAgain ||= role.named !== undefined && role.named !== role.lostTo;
    } else if (holder.client_instance_id !== env.process) {
      role.mayPend = true;
      if (stands && holder.holder_state === "live") role.mayLose = false;
    } else if (answer.result === "lease") {
      if (stands && (this.#lastSent.get(key) ?? 0) >= role.supersededAt) {
        role.mayLose = false;
        role.ownAt = this.#now();
      }
      if (answer.holder_epoch > role.heard) role.mayHear = answer.holder_epoch;
      if (role.lost) this.#judgeLate(l);
    }
  }

  #wantsForce(l: Letter, sentAt: number): void {
    const role = this.#roles[l];
    const connection = this.#inConnection();
    const { wordAt } = role;
    const now = this.#now();
    role.unnamedAt = now;
    if (now - sentAt >= FIRST_WAIT_MS) return;
    this.#later(SOON_MS, () => {
      if (connection !== this.#inConnection() || !this.#up || this.#stopping) return;
      if (wordAt !== role.wordAt || role.forcedBlindAt >= now) return;
      this.#fail(
        "epoch",
        `a soft claim of ${l} was refused without a name, and no claim by force has gone out ${SOON_MS} ms later`
      );
    });
  }

  #judgeKeeper(l: Letter, key: string, isKept: boolean, epoch: bigint): void {
    const role = this.#roles[l];
    const now = this.#now();
    const claim = keyOf("claim", l);
    const sentAt = this.#lastSent.get(key) ?? 0;
    const isSoft = role.asked === "soft" && (!role.askSent || role.claimed === "soft");
    const isForced = role.asked === "hard" && role.askSent;
    const isOver = isForced && role.askedOf > 0n && epoch > role.askedOf;
    role.keeperRead = isKept && sentAt >= role.askedAt && (isSoft || isOver);
    role.keeps = role.keeperRead && !role.unanswered.has(claim) && this.#mayRest(l, "claim");
    const isWaiting = now < (this.#notUntil.get(claim) ?? 0);
    if (role.keeps && isWaiting && now - sentAt < FIRST_WAIT_MS) this.#wantsToHear(l, "lost");
  }

  #judgeRefused(l: Letter, env: Env, holder: Holder): void {
    const role = this.#roles[l];
    if (holder?.session === env.session || role.isGivenUp) this.#wantsToHear(l, "pending");
    else if (!holder || keepsRole(env, holder)) this.#wantsToHear(l, "lost");
  }

  #wantsToHear(l: Letter, word: "pending" | "lost"): void {
    const role = this.#roles[l];
    const connection = this.#inConnection();
    const { askedAt, namedAt } = role;
    this.#later(LOST_WITHIN_MS, () => {
      if (connection !== this.#inConnection() || !this.#up || this.#stopping) return;
      if (!role.wants || askedAt !== role.askedAt || namedAt !== role.namedAt) return;
      if (role.told === word && (word === "pending" || role.toldAt >= askedAt)) return;
      this.#fail(
        HEARS,
        `an answer about role ${l} calls for the word ${word}, and ${LOST_WITHIN_MS} ms later the last one is ${role.told}`
      );
    });
  }

  #standsInOwnName(l: Letter, key: string): void {
    const role = this.#roles[l];
    if (role.ownNameSince !== undefined) return;
    const since = Math.max(role.owed.get(key) ?? this.#now(), role.waitsSince);
    const out = this.#out;
    role.ownNameSince = since;
    this.#later(since + SAID_WITHIN_MS - this.#now(), () => {
      if (out !== this.#out || role.ownNameSince !== since || role.silentAt >= since) return;
      if (!role.wants || this.#stopping) return;
      this.#fail(
        HEARS,
        `each claim of role ${l} was refused in the session's own name for ${SAID_WITHIN_MS} ms, and the host has not heard that it has no answer`
      );
    });
  }

  #wantsWord(l: Letter): void {
    const role = this.#roles[l];
    const out = this.#out;
    const connection = this.#connection;
    const { wordAt } = role;
    this.#later(LOST_WITHIN_MS, () => {
      if (out !== this.#out || connection !== this.#connection || !this.#up) return;
      if (wordAt !== role.wordAt) return;
      if (this.#stopping || !role.wants || role.told !== undefined || role.asked !== undefined) {
        return;
      }
      this.#fail(
        HEARS,
        `a claim of role ${l} was refused ${LOST_WITHIN_MS} ms ago, and the host has heard nothing of the role`
      );
    });
  }

  #judgeWish(l: Letter): void {
    const role = this.#roles[l];
    const { askedAt } = role;
    const out = this.#out;
    const [claim, read, release] = [keyOf("claim", l), keyOf("read", l), keyOf("release", l)];
    const hasGone = (key: string) => (this.#lastSent.get(key) ?? 0) >= askedAt;
    let idle = 0;
    const look = (): void => {
      if (out !== this.#out || askedAt !== role.askedAt || role.asked === undefined) return;
      if (role.lost || role.askUnclear || this.#stopping || !this.#sees(this.#rights, l)) return;
      if (hasGone(claim) || (role.asked === "hard" && hasGone(read))) return;
      const now = this.#now();
      const isNew = !this.#up || !this.#beaten || now - this.#upAt < SOON_MS;
      const releases =
        now - role.modeAt < this.#bound + SOON_MS ||
        role.unanswered.has(release) ||
        now < (this.#mayWait.get(release) ?? 0);
      idle = isNew || releases || this.#asksStill(l) ? 0 : idle + 1;
      if (idle > 2) {
        this.#fail(
          "epoch",
          `the host has asked for role ${l}, no other call on its holder is open, and no claim has gone out for it`
        );
        return;
      }
      this.#later(SOON_MS, look);
    };
    this.#later(SOON_MS, look);
  }

  #judgeLate(l: Letter): void {
    const role = this.#roles[l];
    const { lease } = role;
    const out = this.#out;
    const connection = this.#connection;
    this.#later(FIRST_WAIT_MS, () => {
      if (out !== this.#out || connection !== this.#connection || !this.#up) return;
      if (this.#stopping || lease !== role.lease || !role.lost) return;
      if (lease === undefined || lease.released || role.goes === lease.epoch) return;
      this.#fail(
        "epoch",
        `role ${l} is lost for the host, a late claim has made the session its holder, and no release has gone out for ${FIRST_WAIT_MS} ms`
      );
    });
  }

  #forgetPages(l: Letter): void {
    this.#roles[l].begun += 1;
    this.#roles[l].reading = UNREAD;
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
    } else if (
      !brought.some((c) => isDeepStrictEqual([copy, envelope], [c, decodeEnvelope(c.body)]))
    ) {
      this.#fail("only a new read", `the host gets ${m.name} changed: ${copy.body}`);
    } else if (this.#owedEnds.has(m.name)) {
      this.#fail("order", `${m.name} comes back while its receipt or refusal is not settled`);
    }
    if (this.#isOpen(l, m.name))
      this.#fail("order", `the host gets ${m.name} beside its open call`);
    const first = this.#comesFirst(l, placeOf(Number(m.copy.seq)));
    if (first !== undefined) {
      this.#fail("order", `the host gets ${m.name} before ${first.name}`);
    }
  }

  #comesFirst(l: Letter, place: number, among = (_: Stored) => true): Stored | undefined {
    return this.#roles[l].mail.find((m) => {
      const isEarlier = placeOf(Number(m.copy.seq)) < place;
      return isEarlier && among(m) && !m.missed && this.#isToCome(l, m);
    });
  }

  #isToCome(l: Letter, m: Stored): boolean {
    return (
      !m.ended &&
      isGiven(m) &&
      this.#sees(this.#rights, l, m) &&
      !this.#record.has(m.name) &&
      !this.#isOpen(l, m.name) &&
      !this.#untaken.has(m.name)
    );
  }

  #leftOpen(l: Letter): string | undefined {
    return this.#roles[l].mail.find(({ name }) => this.#isOpen(l, name) || this.#owedEnds.has(name))
      ?.name;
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
    const since = this.#now() - this.#stoppedAt;
    if (this.#stopping && since >= PAUSE_MS) {
      this.#fail(
        "the end",
        `the host gets ${call.what} ${since} ms after the program was told to end`
      );
    }
    if (call.count !== role.taken) {
      this.#fail(
        "the number",
        `${call.what} carries ${call.count}, and the library has taken in ${role.taken}`
      );
    }
    role.gapsOff = role.gapsOff.filter(({ gapAt }) => gapAt !== call.gapAt);
    const isPast = (gap: HostCall) => isLater(call, gap) && !this.#cameFirst(call.what, gap.what);
    if (call.gapAt === undefined && role.gapsOff.some(isPast)) {
      this.#fail(
        "order",
        `the host gets ${call.what}, and a gap that it put off before has not come again`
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
    if (word !== "not now" && m !== undefined && this.#isUnderWay(l)) {
      if (!this.#owedEnds.has(m.name)) this.#owedEnds.set(m.name, 0n);
    }
    const first = role.off;
    if (word === "not now") {
      role.taken += 1;
      if (first === undefined || isLater(first, call)) role.off = call;
      if (call.gapAt !== undefined) role.gapsOff.push(call);
      if (call.begun !== role.begun) {
        this.#moves(l);
        this.#readsAnew(l);
        if (m !== undefined) {
          this.#brought.delete(m.copy.copy);
          role.reading = UNREAD;
        }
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
    if (!role.gapsGiven.has(at)) {
      this.#fail(
        "only a new read",
        `the host gets a gap of ${l} at ${at}, and no page gave that time`
      );
    }
    const what = gapName(l, at);
    if (role.savedHere.has(at)) {
      this.#fail("order", `the host gets a gap of ${l} again that it has saved`);
    }
    if (this.#isOpen(l, what)) {
      this.#fail("order", `the host gets a gap of ${l} beside its open call`);
    }
    const { after, bound } = role.gapsKnown.get(at) ?? { after: 0, bound: 0 };
    if (bound > role.reading.reached && !role.reading.isOver) {
      this.#fail(
        "order",
        `the host gets a gap of ${l}, and the read has not come as far as its place`
      );
    }
    const isBefore = (m: Stored) =>
      this.#brought.has(m.copy.copy) && (m.copy.seq <= after || this.#cameFirst(m.name, what));
    const first = this.#comesFirst(l, behind(bound), isBefore);
    if (first !== undefined) {
      this.#fail("order", `the host gets a gap of ${l} before ${first.name}`);
    }
    const isLeft = (older: number) => {
      const name = gapName(l, older);
      return !role.gapsSaved.has(older) && !this.#isOpen(l, name) && !this.#untaken.has(name);
    };
    if ([...role.gapsDue].some((older) => older < at && isLeft(older))) {
      this.#fail(
        "order",
        `the host gets a gap of ${l}, and not an older one that this session knows and the host has not saved`
      );
    }
  }

  #judgeEnd(verb: "receipt" | "refuse", m: Stored): void {
    const record = this.#record.get(m.name);
    const isBroken = m.kind === "broken";
    if (verb === "receipt" && (isBroken || record !== "handled")) {
      this.#fail("no loss", `a receipt ends ${m.name}, and the host has no record of it`);
    } else if (verb === "refuse" && isBroken && record === undefined) {
      this.#fail("no loss", `a refusal ends ${m.name}, and the host has not heard of it`);
    } else if (verb === "refuse" && !isBroken && record !== "never") {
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

  #judgeTold(l: Letter, told: "held" | "pending" | "lost" | "not allowed"): void {
    const role = this.#roles[l];
    const { lease } = role;
    if (told === role.told) {
      const isNews = role.mayHearAgain || (told === "lost" && role.lostAgain);
      if (!isNews) this.#fail(HEARS, `the host is told twice that role ${l} is ${told}`);
    } else if (told === "held" && role.lost) {
      this.#fail(
        "epoch",
        `the host is told that role ${l} is held again, was told that it is lost, and has not asked for it`
      );
    } else if (told === "not allowed" && !role.mayBar) {
      this.#fail(
        HEARS,
        `the host is told that role ${l} is not allowed, and no answer has said so`
      );
    } else if (told === "pending" && !role.mayPend) {
      this.#fail(
        HEARS,
        `the host is told that role ${l} is pending, and no answer has named another process of its session`
      );
    }
    if (role.isUp && told !== "not allowed") {
      this.#fail(HEARS, `the host has given role ${l} up, and is told that it is ${told}`);
    }
    if (told === "pending" && role.told === "held" && role.isGivenUp) {
      this.#fail(
        "epoch",
        `the host is told that role ${l} is pending, and not first that its hold is over`
      );
    }
    role.mayHearAgain = false;
    role.lostAgain = false;
    if (told !== "held") role.ownNameSince = undefined;
    if (told === "lost") role.lostTo = role.named;
    if (told === "not allowed" || (told === "lost" && role.keeps)) role.asked = undefined;
    role.keeps = false;
    role.keeperRead = false;
    const isAsked = role.asked !== undefined;
    role.lost = told === "lost" && !isAsked;
    role.askUnclear = told === "lost" && isAsked && role.heldSinceAsk;
    if (told === "held") {
      role.heldSinceAsk = isAsked;
      return;
    }
    this.#settled(l);
    if (told === "pending" && role.barred) {
      this.#fail(
        "only what it may get",
        `the host is told that role ${l} is pending, and the present rights do not allow it`
      );
    }
    if (told !== "lost") return;
    if (isAsked && role.yields && role.told !== "held") {
      this.#fail(
        "epoch",
        `the host is told that role ${l} is lost, and its claim still wins against that holder`
      );
    }
    const since = this.#now() - role.supersededAt;
    if (since < FIRST_WAIT_MS && role.whoAt < role.supersededAt) {
      this.#fail(
        "epoch",
        `the host is told that role ${l} is lost ${since} ms after a superseded, and no answer has said who holds it`
      );
    }
    if (!role.mayLose) {
      this.#fail("epoch", `the host is told that role ${l} is lost, and no answer has said so`);
    }
    if (lease === undefined || lease.released) return;
    const isOurSession = lease.session === this.#env?.session;
    const isOurProcess = lease.process === this.#env?.process;
    if (role.heard === 0n && isOurProcess && !isOurSession) {
      this.#fail(
        "epoch",
        `the host is told that role ${l} is lost, and the last session of its own process has it`
      );
    }
    if (role.told !== "held") return;
    if (
      isOurSession &&
      !isOurProcess &&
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

  #judgeNewer(l: Letter): void {
    const role = this.#roles[l];
    role.toldNewer = true;
    role.newerTold += 1;
    const newer = role.mail.filter(({ kind }) => kind === "newer").length;
    if (role.newerTold <= newer) return;
    this.#fail(
      HEARS,
      `the host is told ${role.newerTold} times that a message of role ${l} waits for a newer release, and there are ${newer}`
    );
  }

  #judgeSilent(l: Letter): void {
    const role = this.#roles[l];
    role.silentAt = this.#now();
    const named = this.#now() - role.waitsSince;
    const isUnheard = [...role.unheardSince.values()].some(
      (since) => this.#now() - since >= SILENT_AFTER_MS
    );
    if (role.told === "pending" && named < SILENT_AFTER_MS && !isUnheard) {
      this.#fail(
        HEARS,
        `the host is told that role ${l} has no answer, and ${named} ms ago an answer named the process or the session that it waits for`
      );
    }
    const since = Math.min(role.steppedAt, ...role.owed.values());
    const waited = role.owed.size === 0 ? 0 : this.#now() - since;
    if (waited >= SILENT_AFTER_MS) return;
    this.#fail(
      HEARS,
      `the host is told that role ${l} has no answer, and it has waited for ${waited} ms`
    );
  }

  #judgeQuiet(): void {
    const { faults, stuck, script } = this.#run;
    for (const l of LETTERS) {
      this.#judgeUnsaid(l);
      if (!stuck?.endsWith(` ${l}`) && !this.#roles[l].askUnclear) this.#judgeRest(l);
    }
    if (stuck === undefined && faults.length === 0) {
      const next = script.seen?.[this.#inOrder];
      if (next === undefined) return;
      this.#fail(
        "the run",
        `${next} did not come in its order, so the script did not bring about what it is for`
      );
    }
    const [only, ...others] = faults;
    const isActed = (call: string) => (this.#acted.get(call) ?? 0) > 0;
    if (stuck !== undefined && !isActed(stuck)) {
      this.#fail("the run", `no ${stuck} went out, so none stayed without an answer`);
    }
    if (only !== undefined && others.length === 0 && !isActed(only.call)) {
      this.#fail(
        "the run",
        `the call ${only.call} never went out, or its fault found nothing to do`
      );
    }
  }

  #judgeUnsaid(l: Letter): void {
    const role = this.#roles[l];
    const now = this.#now();
    const isTried = (key: string) => now - (this.#lastSent.get(key) ?? 0) < LONGEST_WAIT_MS;
    const oldest = Math.min(now, ...[...role.owed].flatMap(([k, at]) => (isTried(k) ? [at] : [])));
    if (!role.wants || role.silentAt >= oldest || now - oldest <= SAID_WITHIN_MS) return;
    this.#fail(
      "at the end",
      `a call of role ${l} has had no answer for ${now - oldest} ms, and the host has not heard it`
    );
  }

  #judgeRest(l: Letter): void {
    const role = this.#roles[l];
    if (this.#stopping && role.wants && !role.isHeldAtStop) return;
    const holding = this.#holding(l);
    const other = holding?.session === OTHER_SESSION && this.#lives(holding);
    const want = role.wants && this.#sees(this.#rights, l) && !other && !role.lost;
    const holds = this.#holdsNow(l);
    const held = role.told === "held";
    const fail = (text: string) => this.#fail("at the end", text);
    const isByForce = role.wants && role.asked === "hard" && !role.heldSinceAsk;
    if (isByForce && !held && this.#sees(this.#rights, l)) {
      fail(`the host has asked for role ${l} by force, and no claim by force has gone out for it`);
    }
    if (want && !holds) {
      fail(`the host wants role ${l} and nobody else holds it, and the session does not hold it`);
    } else if (want && !held) {
      fail(`the session holds role ${l}, and its host was last told ${role.told}`);
    } else if (!want && holds) {
      fail(`the session still holds role ${l}, which it should not`);
    } else if (!want && role.wants && held) fail(`the host still takes role ${l} for held`);
    if (!want) return;
    for (const m of role.mail) {
      if (!this.#sees(this.#rights, l, m)) continue;
      if (m.kind !== "newer") {
        if (!m.ended) fail(`${m.name} (${m.kind}) is still in the mailbox`);
      } else if (m.ended) {
        this.#fail("no loss", `${m.name} is newer than the library knows, and it is gone`);
      } else if (!role.toldNewer) {
        fail(`the host has not heard that ${m.name} waits for a newer release`);
      }
    }
    if (role.gapAt > 0 && !role.gapsSaved.has(role.gapAt)) {
      fail(`the host has not saved the last gap of role ${l}`);
    }
    for (const at of role.gapsDue) {
      if (!role.gapsSaved.has(at)) {
        fail(`the host has not saved each gap of role ${l} that this session knows`);
      }
    }
  }
}

function isUs(env: Env, holder: Holder): holder is RoleLeaseHolder {
  return holder?.session === env.session && holder.client_instance_id === env.process;
}

function keepsRole(env: Env, holder: Holder): boolean {
  if (!holder || holder.session === env.session) return false;
  const isLast = holder.session === env.previous && holder.client_instance_id === env.process;
  return holder.holder_state === "live" && !holder.handed_back && !isLast;
}

function isMine(lease: Lease | undefined, env: Env, epoch: bigint): boolean {
  return (
    lease !== undefined && !lease.released && lease.session === env.session && lease.epoch === epoch
  );
}

function wordOf(role: RoleState, isAgain: boolean): RoleReleaseMode {
  if (role.barred || (role.shut && role.wants)) return "release";
  if (isAgain && role.modeAt < role.goesAt) return role.goesBy ?? "release";
  return role.handsBack ? "hand_back" : "release";
}

const placeOf = (seq: number): number => 2 * seq;
const behind = (seq: number): number => placeOf(seq) + 1;
const gapName = (l: Letter, at: number): string => `gap ${l} ${at}`;

function byPlace(call: HostCall, other: HostCall): number {
  return call.place - other.place || call.nth - other.nth;
}

function isLater(call: HostCall, other: HostCall): boolean {
  const isFixed = call.gapAt === undefined && other.gapAt === undefined;
  return byPlace(call, other) > 0 && (isFixed || call.nth > other.nth);
}

function isGiven({ kind }: Stored): boolean {
  return kind !== "broken" && kind !== "newer";
}
