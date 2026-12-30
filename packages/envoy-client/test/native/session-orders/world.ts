import {
  heartbeatFence,
  newSession,
  type Session,
  type SessionAct,
  type SessionEvent,
  step,
} from "../../../src/native/session";
import type { SessionUnder } from "../../../src/native/session-rights";
import { rightsAt, SESSION } from "../session-judge/context";
import { EMPTY_HOST, type Host } from "../session-judge/host";
import { type Copy, Judge, type Seen } from "../session-judge/judge";
import type { SessionService } from "../session-mail/service";
import type { Moment } from "../session-mail/types";
import { draw } from "./draw";
import { type Ended, endsPresence } from "./ending";
import {
  gives,
  HOST_CALLS,
  type Late,
  NOT_LATE,
  namesList,
  onTimeWith,
  savesNews,
  tells,
} from "./host-side";
import { known } from "./known";
import { OwnService } from "./own-service";
import type { Restore } from "./stored";
import type { Link, Unanswered, Way } from "./ways";
import { arrive, closeLink, receive, sendBeat, sendCall } from "./world-wire";

const START_MS = 1_800_000_000_000;
const MOST_STEPS_AT_ONCE = 200;

export const REACHES = [
  "a page of hidden copies only",
  "a new connection with a full row",
  "a restore with open calls",
  "a refusal that crosses a break",
] as const;
export type Reach = (typeof REACHES)[number];

const CAPABILITIES: SessionEvent = { kind: "capabilities", capabilities: ["steer"] };

export class World implements Seen {
  readonly judge: Judge;
  readonly own: OwnService;
  readonly reached: Map<Reach, number>;
  now: number;
  state: Session;
  at: number | undefined;
  level: number;
  link: Link | undefined;
  old: Link | undefined;
  ways: readonly Way[];
  host: Host;
  last: bigint;
  store: string;
  copies: readonly Copy[];
  messages = 0;
  canJudgeTopics: boolean;
  beats = 0;
  beatBy: number | undefined;
  calls = 0;
  reads = 0;
  moment: Moment | undefined;
  restored: readonly Restore[];
  lostFromLog: readonly string[];
  refusalLinks: ReadonlyMap<string, string>;
  unanswered: ReadonlyMap<string, Unanswered>;
  outward: unknown[] | undefined;
  heardStore = "";
  leftStores: ReadonlySet<string> = new Set();
  late: Late = NOT_LATE;
  program = "program-1";
  isRefusedByPlan = false;
  ended: Ended | undefined;

  constructor(from?: World) {
    if (from === undefined) {
      this.now = START_MS;
      this.own = new OwnService(this.now);
      this.judge = new Judge(HOST_CALLS);
      this.reached = new Map();
      this.level = 1;
      this.ways = [];
      this.host = EMPTY_HOST;
      this.last = 0n;
      this.store = "mailbox-1";
      this.copies = [];
      this.canJudgeTopics = true;
      this.restored = [];
      this.lostFromLog = [];
      this.refusalLinks = new Map();
      this.unanswered = new Map();
      this.state = newSession({
        session: SESSION,
        options: { changes: [], isNew: true, listConfirmedAt: this.now },
        limits: { hostCalls: HOST_CALLS },
      });
      this.take(CAPABILITIES);
      return;
    }
    this.own = new OwnService(from.now, from.own);
    this.judge = from.judge.copy();
    this.reached = from.reached;
    this.late = from.late;
    this.program = from.program;
    this.ended = from.ended;
    this.now = from.now;
    this.state = from.state;
    this.at = from.at;
    this.level = from.level;
    this.link = from.link;
    this.old = from.old;
    this.ways = from.ways;
    this.host = from.host;
    this.last = from.last;
    this.store = from.store;
    this.copies = from.copies;
    this.messages = from.messages;
    this.canJudgeTopics = from.canJudgeTopics;
    this.beats = from.beats;
    this.beatBy = from.beatBy;
    this.calls = from.calls;
    this.reads = from.reads;
    this.moment = from.moment;
    this.restored = from.restored;
    this.refusalLinks = from.refusalLinks;
    this.unanswered = from.unanswered;
    this.heardStore = from.heardStore;
    this.leftStores = from.leftStores;
    this.lostFromLog = from.lostFromLog;
  }

  get service(): SessionService {
    return this.own.live;
  }

  key(isHealing = false): string {
    return known(this, isHealing);
  }

  isOwedALoss(): boolean {
    return this.judge.losses(this).length > 0;
  }

  reach(what: Reach): void {
    this.reached.set(what, (this.reached.get(what) ?? 0) + 1);
  }

  take(event: SessionEvent): void {
    const { state, acts, at } = step(this.state, event, this.now, draw);
    this.state = state;
    this.at = at;
    const words: (() => SessionEvent)[] = [];
    for (const act of acts) this.#carryOut(act, words);
    for (const word of words) this.take(word());
  }

  settle(): void {
    for (let steps = 0; this.at !== undefined && this.at <= this.now; steps += 1) {
      if (steps > MOST_STEPS_AT_ONCE) {
        this.judge.fail("6: the library does not come to rest");
        return;
      }
      this.take({ kind: "time" });
    }
    if (this.link !== undefined) this.judge.rests(this);
  }

  /** @internal The host answers what comes in one step only after all of it, as its word can come back only then. */
  #carryOut(act: SessionAct, words: (() => SessionEvent)[]): void {
    switch (act.kind) {
      case "call":
        sendCall(this, act.call, act.request);
        return;
      case "give": {
        const word = gives(this, act.call, act.item);
        if (word !== undefined) words.push(() => word);
        return;
      }
      case "save": {
        const { failed } = this.late;
        const asked = failed?.id === act.id ? failed.asked : this.host.changes;
        const save = { id: act.id, news: act.news, asked };
        if (this.late.next.has("save"))
          this.late = { ...this.late, next: onTimeWith(this, "save"), save };
        else words.push(() => savesNews(this, save));
        return;
      }
      case "whole":
        this.judge.asked();
        if (this.late.next.has("whole"))
          this.late = { ...this.late, next: onTimeWith(this, "whole"), isAsked: true };
        else words.push(() => namesList(this));
        return;
      case "tell":
        tells(this, act.notice);
        return;
      case "sign-in-again":
        words.push(() => ({ kind: "signed-in-again" }));
        return;
      case "beat-by":
        this.beatBy = act.at;
        return;
      case "line":
        if (act.what === "unsafe-receipt") {
          this.judge.fail("4: the library's own check stops a receipt");
        }
        return;
      case "end-presence":
        endsPresence(this);
        words.push(() => ({ kind: "presence-ended" }));
        return;
      case "failed":
        throw act.error;
    }
  }

  connects(): void {
    if (this.link !== undefined) this.#retire(this.link);
    const name = this.service.connect({
      session: SESSION,
      program: this.program,
      rights: rightsAt(this.level).scope,
    });
    if (this.host.open.length === HOST_CALLS) this.reach("a new connection with a full row");
    this.judge.connects(this.now);
    this.unanswered = new Map();
    this.link = { name, version: 0, level: this.level };
    this.take({ kind: "up", under: this.#under() });
    this.link = { ...this.link, version: heartbeatFence(this.state).connection };
    this.settle();
  }

  breaks(): void {
    for (const link of [this.link, this.old]) if (link !== undefined) closeLink(this, link);
    this.link = undefined;
    this.old = undefined;
    this.judge.disconnects(this.now);
    this.take({ kind: "down" });
    this.settle();
  }

  turns(level: number): void {
    this.level = level;
    if (this.link !== undefined) this.#retire(this.link);
    this.link = undefined;
    this.judge.disconnects(this.now);
    this.judge.newRights();
    this.take({ kind: "rights", under: this.#under() });
    this.settle();
  }

  #under(): SessionUnder {
    const { context, scope } = rightsAt(this.level);
    return { context_id: context, rights: scope };
  }

  #retire(link: Link): void {
    if (this.old !== undefined) closeLink(this, this.old);
    this.old = link;
  }

  /** @internal The request reaches the service, whose answer is then on its way. */
  arrives(i: number): void {
    arrive(this, i);
  }

  /** @internal An answer or a live copy reaches the library. */
  comes(i: number): void {
    receive(this, i);
  }

  serves(i: number): void {
    this.arrives(i);
    this.comes(this.ways.length - 1);
  }

  beat(): void {
    sendBeat(this);
  }

  next(): number | undefined {
    const due = [this.at, this.link === undefined ? undefined : this.beatBy].filter(
      (at) => at !== undefined && at > this.now
    ) as number[];
    return due.length === 0 ? undefined : Math.min(...due);
  }

  passes(to: number): void {
    this.now = to;
    this.own.passes(to);
    if (this.beatBy !== undefined && this.beatBy <= to && this.link !== undefined) this.beat();
    this.settle();
  }
}
