import type {
  HeartbeatMailRequest,
  SessionMailPage,
  SessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import {
  heartbeatFence,
  heartbeatMail,
  newSession,
  type Session,
  type SessionAct,
  type SessionEvent,
  type SessionItem,
  type SessionRequest,
  step,
} from "../../../src/native/session";
import type { SessionService } from "../session-mail/service";
import type { Delivery, Moment } from "../session-mail/types";
import { EMPTY_HOST, gapName, type Host, nameOf, withOne } from "./host";
import { type Late, namesList, NOT_LATE, onTimeWith, savesNews } from "./host-side";
import { type Copy, Judge, type Seen } from "./judge";
import { known } from "./known";
import { kindOf } from "./open";
import { OwnService } from "./own-service";
import type { Restore } from "./stored";
import { awaited, type Link, type Unanswered, type Way } from "./ways";
import {
  answerOf,
  heartbeatAnswerOf,
  heartbeatOf,
  liveOf,
  mustAnswer,
  RIGHTS,
  requestOf,
  SESSION,
  sees,
} from "./wire";

const START_MS = 1_800_000_000_000;
const MOST_STEPS_AT_ONCE = 200;
export const HOST_CALLS = 2;
const LONGEST_PAUSE_MS = 37_500;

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
  messages: number;
  canJudgeTopics: boolean;
  beats: number;
  beatBy: number | undefined;
  calls: number;
  reads: number;
  moment: Moment | undefined;
  restored: readonly Restore[];
  lostFromLog: readonly string[];
  #refusals: ReadonlyMap<string, string>;
  unanswered: ReadonlyMap<string, Unanswered>;
  outward: unknown[] | undefined;
  heardStore = "";
  leftStores: ReadonlySet<string> = new Set();
  late: Late = NOT_LATE;
  program = "program-1";

  constructor(from?: World) {
    if (from === undefined) {
      this.now = START_MS;
      this.own = new OwnService(this.now);
      this.own.live.settings.hostCalls = HOST_CALLS;
      this.judge = new Judge(HOST_CALLS);
      this.reached = new Map();
      this.level = 1;
      this.ways = [];
      this.host = EMPTY_HOST;
      this.last = 0n;
      this.store = "mailbox-1";
      this.copies = [];
      this.messages = 0;
      this.canJudgeTopics = true;
      this.beats = 0;
      this.calls = 0;
      this.reads = 0;
      this.restored = [];
      this.lostFromLog = [];
      this.#refusals = new Map();
      this.unanswered = new Map();
      this.state = newSession({
        session: SESSION,
        options: { changes: [], isNew: true },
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
    this.#refusals = from.#refusals;
    this.unanswered = from.unanswered;
    this.heardStore = from.heardStore;
    this.leftStores = from.leftStores;
    this.lostFromLog = from.lostFromLog;
  }

  /** @internal To touch it makes it this world's own. To look at it, take `own.plain`. */
  get service(): SessionService {
    return this.own.live;
  }

  key(isHealing = false): string {
    return known(this, isHealing);
  }

  gapsAbout(): readonly string[] {
    const gaps = this.own.plain.records.sessions.get(SESSION)?.gaps ?? [];
    const { row, mailbox, attempts } = this.state;
    return [
      ...gaps,
      ...mailbox.savedGaps,
      ...attempts.flatMap((one) => (one.kind === "mail" ? (one.read.confirmed ?? []) : [])),
      ...row.entries.flatMap(({ item }) => ("gap" in item ? [item.gap] : [])),
    ].map(gapName);
  }

  isOwedALoss(): boolean {
    return this.judge.losses(this).length > 0;
  }

  reach(what: Reach): void {
    this.reached.set(what, (this.reached.get(what) ?? 0) + 1);
  }

  take(event: SessionEvent): void {
    const { state, acts, at } = step(this.state, event, this.now, () => 0);
    this.state = state;
    this.at = at;
    const words: SessionEvent[] = [];
    for (const act of acts) this.#carryOut(act, words);
    for (const word of words) this.take(word);
  }

  settle(): void {
    for (let steps = 0; this.at !== undefined && this.at <= this.now; steps += 1) {
      if (steps > MOST_STEPS_AT_ONCE) {
        this.judge.fail("6: the library does not come to rest");
        return;
      }
      this.take({ kind: "time" });
    }
    for (const { rule, verb } of this.own.broken) this.judge.fail(`service: ${rule} (${verb})`);
  }

  #carryOut(act: SessionAct, words: SessionEvent[]): void {
    switch (act.kind) {
      case "call":
        this.#call(act.call, act.request);
        return;
      case "give":
        this.#given(act.call, act.item, words);
        return;
      case "save":
        if (this.late.next.has("save"))
          this.late = { ...this.late, next: onTimeWith(this, "save"), save: act };
        else words.push(savesNews(this, act));
        return;
      case "whole":
        this.judge.asked();
        if (this.late.next.has("whole"))
          this.late = { ...this.late, next: onTimeWith(this, "whole"), isAsked: true };
        else words.push(namesList(this));
        return;
      case "tell":
        this.outward?.push(act.notice);
        if ("since" in act.notice) this.judge.standsStill(act.notice.since, this.now);
        if (act.notice.kind === "changes-silent") this.judge.waitsFor(act.notice.topics, this.host);
        if (act.notice.kind === "mail-silent") this.judge.silent(true);
        else if (act.notice.kind === "mail-answers") this.judge.silent(false);
        else if (act.notice.kind === "call-unfit") {
          this.judge.fail(`service: a ${act.notice.call} is refused as malformed`);
        } else if (
          act.notice.kind === "last-handled" &&
          !this.host.handled.has(act.notice.messageId)
        ) {
          this.judge.fail("4: the host hears that it handled a copy that it never handled");
        }
        return;
      case "beat-by":
        this.beatBy = act.at;
        return;
      case "line":
        if (act.what === "unsafe-receipt") {
          this.judge.fail("4: the library's own check stops a receipt");
        }
        return;
      case "failed":
        throw act.error;
    }
  }

  #call(call: number, request: SessionRequest): void {
    const { link } = this;
    if (link === undefined) {
      this.judge.fail("limits: a call goes out while no connection stands");
      return;
    }
    const frame = requestOf(this.program, link.level, call, request);
    const opens = kindOf(request, this.judge.isListed);
    this.outward?.push(request);
    this.calls += 1;
    if (request.verb === "mail") this.reads += 1;
    this.judge.sent(call, request, String.fromCharCode(...frame.body.subarray(50)), this);
    this.unanswered = new Map(this.unanswered).set(awaited(request), { call });
    if (request.verb === "refuse") {
      const name = `${request.request.mailbox_id}/${request.request.seq}`;
      const before = this.#refusals.get(name);
      if (before !== undefined && before !== link.name)
        this.reach("a refusal that crosses a break");
      this.#refusals = new Map(this.#refusals).set(name, link.name);
    }
    const { service } = this;
    service.send(link.name, frame);
    const asked = service.asked.length - 1;
    this.ways = [
      ...this.ways,
      { kind: "request", link, verb: request.verb, call, asked, request, opens },
    ];
  }

  #given(call: number, item: SessionItem, words: SessionEvent[]): void {
    const name = nameOf(item);
    this.outward?.push({ gives: name, slept: item.kind === "gap" && item.followsSlept });
    this.judge.given(item, this);
    const isRefused = this.host.refused.has(name);
    if (item.kind !== "gap" && (isRefused || this.host.handled.has(name))) {
      if (!isRefused) {
        this.service.hostHandled(SESSION, name);
        this.judge.said(name, "done", false, this.now);
      }
      words.push({ kind: "word", call, word: isRefused ? "never" : "handled-before" });
      return;
    }
    this.host = { ...this.host, open: [...this.host.open, { call, name, item }] };
    if (item.kind !== "gap") this.service.hostHas(SESSION, name);
  }

  connects(): void {
    const { scope } = RIGHTS[this.level] ?? {};
    if (scope === undefined) throw new Error("no such rights");
    if (this.link !== undefined) this.#retire(this.link);
    const name = this.service.connect({ session: SESSION, program: this.program, rights: scope });
    if (this.host.open.length === HOST_CALLS) this.reach("a new connection with a full row");
    this.judge.connects();
    this.unanswered = new Map();
    this.link = { name, version: 0, level: this.level };
    this.take({ kind: "up" });
    this.link = { ...this.link, version: heartbeatFence(this.state).connection };
    this.settle();
  }

  breaks(): void {
    for (const link of [this.link, this.old]) if (link !== undefined) this.#close(link);
    this.link = undefined;
    this.old = undefined;
    this.take({ kind: "down" });
    this.settle();
  }

  /** @internal The program ends without a word, and a new one starts with what the host has on its disk. What only the old one
   * knew is gone. The number of its calls goes on, since the ids of calls have to differ. */
  startsAnew(): void {
    for (const link of [this.link, this.old]) if (link !== undefined) this.#close(link);
    this.link = undefined;
    this.old = undefined;
    const { host } = this;
    this.own.forgetsHost();
    this.host = { ...host, open: [] };
    this.late = NOT_LATE;
    this.program = "program-2";
    this.unanswered = new Map();
    this.beatBy = undefined;
    this.heardStore = "";
    this.leftStores = new Set();
    this.#refusals = new Map();
    this.judge.startsAnew(this.host);
    const { at, topics, changes, isAsked } = host;
    const options = {
      changes,
      isNew: at === undefined,
      listWasAsked: isAsked,
      ...(at === undefined ? {} : { savedList: { at, topics } }),
    };
    const limits = { hostCalls: HOST_CALLS };
    const fresh = newSession({ session: SESSION, options, limits });
    this.state = { ...fresh, calls: this.state.calls };
    this.take(CAPABILITIES);
    this.settle();
  }

  turns(level: number): void {
    this.level = level;
    if (this.link !== undefined) this.#retire(this.link);
    this.link = undefined;
    this.judge.newRights();
    this.take({ kind: "rights" });
    this.settle();
  }

  #retire(link: Link): void {
    if (this.old !== undefined) this.#close(this.old);
    this.old = link;
  }

  #close(link: Link): void {
    const { service } = this;
    service.disconnect(link.name);
    for (let i = this.ways.length - 1; i >= 0; i -= 1) {
      const way = this.ways[i];
      if (way?.link.name !== link.name) continue;
      service.settings.isAway = true;
      this.#run(i);
      service.settings.isAway = false;
    }
  }

  #run(i: number): Way {
    const way = this.ways[i];
    if (way === undefined) throw new Error("no such frame is on its way");
    this.ways = this.ways.filter((other) => other !== way);
    this.own.runs(i, way.kind === "answer" ? way.asked : undefined);
    return way;
  }

  /** @internal The request reaches the service, whose answer is then on its way. */
  arrives(i: number): void {
    const { service } = this;
    const way = this.#run(i);
    if (way.kind !== "request") throw new Error("no request is there");
    this.ways = [...this.ways, { ...way, kind: "answer" }];
    if (this.own.frames !== this.ways.length) throw new Error("the service gave no answer");
    if (way.verb === "receipt") {
      this.judge.placed(service.place(SESSION).seq, way.link.level, this);
    }
  }

  /** @internal An answer or a live copy reaches the library. */
  comes(i: number): void {
    const { service } = this;
    const way = this.#run(i);
    const [frame] = service.drain();
    if (frame === undefined) throw new Error("nothing came");
    this.#hears(way, frame);
    this.settle();
  }

  serves(i: number): void {
    this.arrives(i);
    this.comes(this.ways.length - 1);
  }

  #hears(way: Way, frame: Delivery): void {
    const isPresent = way.link.name === this.link?.name;
    if (way.kind === "live") {
      const { own, live } = liveOf(way.link.level, frame);
      if (isPresent) {
        const isLeft = this.leftStores.has(live.mailbox_id);
        const id = !isLeft && "message_id" in live.copy ? live.copy.message_id : undefined;
        if (!isLeft) this.#hearsStore(live.mailbox_id);
        this.judge.live(live.mailbox_id, live.copy.seq, id);
      }
      this.take({ kind: "live", own, live, connection: way.link.version });
      return;
    }
    if (way.verb === "heartbeat") {
      const mail = heartbeatAnswerOf(way.call, frame.body);
      if (isPresent) {
        this.judge.beaten(mail);
        if (mail?.state === "known") this.#hearsStore(mail.mailbox_id);
      }
      this.take({
        kind: "heartbeat",
        fence: way.fence,
        regular: true,
        ...(mail === undefined ? {} : { mail }),
      });
      return;
    }
    const answer = answerOf(way.verb, frame.body);
    if (answer === undefined) throw new Error("the service's answer cannot be read");
    mustAnswer(way.call, answer);
    if (isPresent) {
      this.#hasAnswer(awaited(way.request), way.call);
      const store =
        "refusal" in answer
          ? answer.refusal.mailbox_id
          : "mailbox_id" in answer.result
            ? answer.result.mailbox_id
            : undefined;
      if (store !== undefined) this.#hearsStore(store);
      const reads = this.ways.flatMap((other) =>
        other.kind !== "live" && other.verb === "mail" ? [other.call] : []
      );
      if (way.verb === "mail" && store !== undefined && this.leftStores.has(store))
        this.judge.outdated();
      else this.judge.answered(way.call, answer, way.request, reads, this);
      if (way.verb === "mail" && "result" in answer)
        this.#hearsPage(way.request, answer.result as SessionMailPage);
      if (way.verb === "refuse") {
        const { mailbox_id, seq } = way.request.request as SessionRefuseRequest;
        this.#refusals = new Map(
          [...this.#refusals].filter(([name]) => name !== `${mailbox_id}/${seq}`)
        );
      }
    }
    this.take({ kind: "answer", call: way.call, answer });
  }

  #hasAnswer(name: string, call: number): void {
    const newest = this.unanswered.get(name);
    if (newest === undefined) return;
    const unanswered = new Map(this.unanswered);
    if (newest.call === call) unanswered.delete(name);
    else unanswered.set(name, { call: newest.call, until: this.now + LONGEST_PAUSE_MS });
    this.unanswered = unanswered;
  }

  #hearsStore(store: string): void {
    if (this.leftStores.has(store)) return;
    const isNews = this.heardStore !== "" && this.heardStore !== store;
    if (isNews) this.leftStores = withOne(this.leftStores, this.heardStore);
    this.heardStore = store;
    if (isNews) this.judge.moves();
    if (isNews) this.unanswered = new Map([...this.unanswered].filter(([verb]) => verb === "list"));
    if (isNews && this.host.open.length > 0) this.reach("a restore with open calls");
  }

  #hearsPage(request: SessionRequest, page: SessionMailPage): void {
    if (page.copies.length > 0 || request.verb !== "mail") return;
    const from = request.request.after.get(SESSION) ?? this.service.place(SESSION).seq;
    const through = page.through.get(SESSION)?.seq ?? 0n;
    const isHidden = ({ store, seq, project }: Copy) =>
      store === page.mailbox_id && seq > from && seq <= through && !sees(this.level, project);
    if (this.copies.some(isHidden)) this.reach("a page of hidden copies only");
  }

  beat(): void {
    const { link } = this;
    if (link === undefined) throw new Error("no connection stands");
    this.beats += 1;
    this.beatBy = undefined;
    const mail = heartbeatMail(this.state) as HeartbeatMailRequest;
    const { service } = this;
    service.send(link.name, heartbeatOf(this.program, link.level, this.beats, mail));
    this.ways = [
      ...this.ways,
      {
        kind: "request",
        link,
        verb: "heartbeat",
        call: this.beats,
        asked: service.asked.length - 1,
        fence: heartbeatFence(this.state),
      },
    ];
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
