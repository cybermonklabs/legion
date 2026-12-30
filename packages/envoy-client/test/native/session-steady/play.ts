import {
  decodeSessionListAnswer,
  decodeSessionMailAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  encodeSessionListAnswer,
  encodeSessionMailAnswer,
  encodeSessionReceiptAnswer,
  encodeSessionRefuseAnswer,
  type HeartbeatMail,
} from "@legion/contracts/envoy-native";
import { heartbeatFence, type SessionAct, type SessionRequest } from "../../../src/native/session";
import { Rig, under } from "../session-bench";
import { rightsAt } from "../session-judge/context";
import { BEATS, STARTS, type Start, WORDS } from "./host";
import { LISTS } from "./lists";
import { MAILS } from "./mails";
import { RECEIPTS, REFUSED_COPIES } from "./receipts";
import { type Answers, type Heard, onTheWire, type Said, Service } from "./service";

const PLAY_MS = 10 * 60_000;
const SETTLED_MS = 5 * 60_000;
const MINUTE_MS = 60_000;
const TRIP_MS = 20;
const BEAT_MS = 90_000;
const FIRST_BEAT_MS = 1_000;
const HOST_MS = 5;
const SIGN_IN_MS = 50;
const MOST_STEPS = 60_000;
/** @internal So many calls of one kind in a minute are a round without a pause, and the play ends. */
export const ROUND = 200;

/** @internal Each part of a play with all that it can be, what is right first. */
export const PARTS = {
  list: LISTS,
  mail: MAILS,
  receipt: RECEIPTS,
  refuse: REFUSED_COPIES,
  heartbeat: BEATS,
  word: WORDS,
  start: STARTS,
};
export type Part = keyof typeof PARTS;

/** @internal By part the names of what goes on for the whole play, two or more of them in turn. A part without a name is right. */
export type Setup = Readonly<Partial<Record<Part, readonly string[]>>>;

export type Sent = SessionRequest["verb"] | "heartbeat";
export type Paces = Readonly<Record<Sent, number>>;

const listWire = onTheWire(encodeSessionListAnswer, decodeSessionListAnswer);
const mailWire = onTheWire(encodeSessionMailAnswer, decodeSessionMailAnswer);
const receiptWire = onTheWire(encodeSessionReceiptAnswer, decodeSessionReceiptAnswer);
const refuseWire = onTheWire(encodeSessionRefuseAnswer, decodeSessionRefuseAnswer);

const OWN = { ...under, context_id: rightsAt(0).context };

const of = <One>(all: Readonly<Record<string, One>>, name: string): One => {
  const one = all[name];
  if (one === undefined) throw new Error(`nothing is called ${name}`);
  return one;
};

class Play {
  readonly sent: Record<Sent, number[]> = {
    list: [],
    mail: [],
    receipt: [],
    refuse: [],
    heartbeat: [],
  };
  readonly #rig = new Rig();
  readonly #service = new Service();
  readonly #due: { readonly at: number; readonly run: () => void }[] = [];
  readonly #turns = new Map<string, number>();
  readonly #start: Start;
  #seen = 0;
  #beatAt: number | undefined;
  #isRemovalTold = false;

  constructor(private readonly setup: Setup) {
    this.#start = of(STARTS, setup.start?.[0] ?? "right");
  }

  run(): Paces {
    const { events } = this.#start;
    for (const [at, event] of events) if (at === 0) this.#rig.event(event);
    this.#rig.event({ kind: "up", under: OWN });
    for (let at = FIRST_BEAT_MS; at < PLAY_MS; at += BEAT_MS)
      this.#after(at, () => this.#beats(true));
    for (const [at, event] of events)
      if (at > 0)
        this.#after(at, () =>
          this.#rig.event(
            event.kind === "up" || event.kind === "rights" ? { ...event, under: OWN } : event
          )
        );
    for (let steps = 0; steps < MOST_STEPS && !this.#isRound(); steps += 1) {
      this.#acts();
      if (!this.#next()) return paces(this.sent);
    }
    return paces(this.sent, true);
  }

  #after(ms: number, run: () => void): void {
    const at = this.#rig.now + ms;
    const index = this.#due.findIndex((one) => one.at > at);
    this.#due.splice(index === -1 ? this.#due.length : index, 0, { at, run });
  }

  #next(): boolean {
    const rig = this.#rig;
    const due = this.#due[0];
    const at = Math.max(rig.now, Math.min(due?.at ?? Infinity, rig.at ?? Infinity));
    if (at > PLAY_MS) return false;
    rig.now = at;
    if (due === undefined || (rig.at !== undefined && rig.at <= at)) rig.event({ kind: "time" });
    else {
      this.#due.shift();
      due.run();
    }
    return true;
  }

  #isRound(): boolean {
    const { now } = this.#rig;
    return Object.values(this.sent).some((all) => {
      const at = all.at(-ROUND);
      return at !== undefined && now - at < MINUTE_MS;
    });
  }

  #acts(): void {
    const { acts } = this.#rig;
    for (; this.#seen < acts.length; this.#seen += 1) {
      const act = acts[this.#seen];
      if (act !== undefined) this.#act(act);
    }
  }

  #act(act: SessionAct): void {
    const rig = this.#rig;
    switch (act.kind) {
      case "call":
        this.sent[act.request.verb].push(rig.now);
        this.#after(TRIP_MS, () => this.#answers(act.call, act.request));
        return;
      case "give": {
        const { word } = this.#named("word", WORDS);
        const isGap = act.item.kind === "gap";
        if (word === "fails")
          this.#after(HOST_MS, () =>
            rig.event({ kind: "failure", call: act.call, error: "fails" })
          );
        else if (word !== "silence")
          this.#after(HOST_MS, () =>
            rig.event({
              kind: "word",
              call: act.call,
              word: isGap && word === "never" ? "handled" : word,
            })
          );
        return;
      }
      case "save":
        this.#after(HOST_MS, () => rig.event({ kind: "saved", id: act.id }));
        return;
      case "whole":
        this.#after(HOST_MS, () =>
          rig.event({
            kind: "whole",
            words: [{ id: `whole-${rig.now}`, topic: "W", kind: "follow" }],
          })
        );
        return;
      case "sign-in-again":
        this.#after(SIGN_IN_MS, () => rig.event({ kind: "signed-in-again" }));
        return;
      case "beat-by": {
        const at = Math.max(act.at, rig.now);
        if (this.#beatAt !== undefined && this.#beatAt <= at) return;
        this.#beatAt = at;
        this.#after(at - rig.now, () => {
          if (this.#beatAt === at) this.#beats(false);
        });
      }
    }
  }

  /** What the part of this name does now, and how often it has done so. */
  #named<One>(
    part: Part,
    all: Readonly<Record<string, One>>
  ): { readonly word: One; readonly turn: number } {
    const isRight = this.#rig.now < this.#start.rightFor;
    const names = (isRight ? undefined : this.setup[part]) ?? ["right"];
    const count = isRight ? 0 : (this.#turns.get(part) ?? 0);
    if (!isRight) this.#turns.set(part, count + 1);
    const name = names[count % names.length] ?? "right";
    const turn = (this.#turns.get(`${part} ${name}`) ?? 0) + 1;
    this.#turns.set(`${part} ${name}`, turn);
    return { word: of(all, name), turn };
  }

  #said<Request, Result>(
    part: Part,
    all: Answers<Request, Result>,
    request: Request
  ): Said<Result> {
    const { word, turn } = this.#named(part, all);
    return word(request, this.#service, turn);
  }

  #heard(call: number, { verb, request }: SessionRequest): Heard {
    switch (verb) {
      case "list":
        return listWire(
          "end" in request ? { result: { status: "ended" } } : this.#said(verb, LISTS, request),
          call
        );
      case "mail":
        return mailWire(this.#said(verb, MAILS, request), call);
      case "receipt":
        return receiptWire(this.#said(verb, RECEIPTS, request), call);
      case "refuse":
        return refuseWire(this.#said(verb, REFUSED_COPIES, request), call);
    }
  }

  #answers(call: number, request: SessionRequest): void {
    const heard = this.#heard(call, request);
    if (heard === "unreadable") this.#rig.event({ kind: "malformed", call });
    else if (heard !== "silence") this.#rig.event({ kind: "answer", call, answer: heard });
  }

  #beats(regular: boolean): void {
    const rig = this.#rig;
    this.#beatAt = undefined;
    this.sent.heartbeat.push(rig.now);
    const fence = { ...heartbeatFence(rig.state), sentAt: rig.now };
    this.#after(TRIP_MS, () => {
      const { word, turn } = this.#named("heartbeat", BEATS);
      const mail = this.#withRemoval(word(this.#service, turn));
      rig.event({ kind: "heartbeat", fence, ...(mail === undefined ? {} : { mail }), regular });
    });
  }

  #withRemoval(mail: HeartbeatMail | undefined): HeartbeatMail | undefined {
    const { removes, rightFor } = this.#start;
    if (removes === undefined || this.#isRemovalTold || this.#rig.now < rightFor) return mail;
    if (mail?.state !== "known") return mail;
    this.#isRemovalTold = true;
    return { ...mail, taken_off: new Map([["no_right", [removes]]]) };
  }
}

/** @internal The most calls of each kind in a minute once the pauses have grown. A round counts from its first minute. */
function paces(sent: Readonly<Record<Sent, readonly number[]>>, isRound = false): Paces {
  const most = (all: readonly number[]): number => {
    const late = all.filter((at) => isRound || at > SETTLED_MS);
    let from = 0;
    return late.reduce((highest, at, index) => {
      while (at - (late[from] ?? at) >= MINUTE_MS) from += 1;
      return Math.max(highest, index - from + 1);
    }, 0);
  };
  return {
    list: most(sent.list),
    mail: most(sent.mail),
    receipt: most(sent.receipt),
    refuse: most(sent.refuse),
    heartbeat: most(sent.heartbeat),
  };
}

export const played = (setup: Setup): Paces => new Play(setup).run();
