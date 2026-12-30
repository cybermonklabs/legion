import type {
  SessionHandled,
  SessionList,
  SessionMailCopy,
  SessionMailPage,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { agentInputSubject } from "@legion/contracts/envoy-native";
import { envelopeText } from "../test/native/envelope-text";
import { type Act, type Ev, type Input, Play, SESSION, type Setup, type Step, type Verb, verbOf } from "./play";

interface Stored {
  readonly copy: SessionMailCopy;
  isHidden: boolean;
}
interface Box {
  readonly id: string;
  copies: Stored[];
  last: bigint;
  place: bigint;
  gaps: SessionMailPageGap[];
}
interface Open {
  readonly verb: Verb;
  readonly nth: number;
  readonly act: Extract<Act, { kind: "call" }>;
  tries: number;
}

const other = "01a2679b-d3f9-7552-956c-c99340dccb93";
const TOPICS = ["A", "B", "C"];

export class Order {
  readonly inputs: Input[] = [];
  readonly play: Play;
  readonly #r: () => number;
  readonly #w: Record<string, number>;
  readonly #boxes = new Map<string, Box>();
  #box: Box;
  #log = "l1";
  #logSeq = 0n;
  #ids = 0;
  #handled: SessionHandled | null = null;
  #list: SessionList = {
    log_id: "l1",
    list_seq: 1n,
    list_id: "list1",
    topics: [],
    leaves_out: [],
    taken_off: new Map(),
  };
  #isList: boolean;
  #open: Open[] = [];
  readonly #counts = new Map<Verb, number>();
  readonly #hostOpen: number[] = [];
  #gives = 0;
  #saves = 0;
  #saveOpen: number | undefined;
  #isWhole = false;
  #fences = 0;
  #lives: { mailbox_id: string; copy: SessionMailCopy | { kind: "gap"; seq: bigint } }[] = [];
  #seen = 0;
  #changes = 0;
  #isUp = false;
  #version = 0;
  #isEnding = false;
  #afterEnd = 0;

  constructor(base: Step, seed: number, random: () => number) {
    this.#r = random;
    const setup: Setup = {
      seed,
      limit: this.#pick([16, 16, 1, 2, 2, 3]),
      options: {
        isNew: random() < 0.2,
        changes: random() < 0.2 ? [{ id: "c0", topic: "A", kind: "follow" }] : [],
        ...(random() < 0.4
          ? { savedList: { at: { logId: "l1", listSeq: 1n }, topics: random() < 0.5 ? ["A"] : [] } }
          : {}),
        ...(random() < 0.15 ? { listWasAsked: true } : {}),
      },
    };
    this.play = new Play(base, setup);
    this.#isList = random() < 0.85;
    this.#box = this.#newBox("m1");
    const weight = (most: number, chance = 0.7) => (random() < chance ? most * random() ** 2 : 0);
    this.#w = {
      time: 3 + 3 * random(),
      answer: 6 + 6 * random(),
      live: 4,
      word: 2 + 6 * random(),
      beat: weight(4, 0.9),
      store: 1 + weight(6),
      restore: weight(0.6),
      swap: weight(0.6),
      log: weight(0.2, 0.4),
      gap: weight(1),
      hide: weight(0.6),
      again: weight(1),
      place: weight(0.4),
      breaks: weight(0.8),
      rights: weight(0.25, 0.4),
      regular: weight(1),
      caps: weight(0.4, 0.4),
      change: weight(1.5),
      save: 5,
      whole: 5,
      close: weight(0.25, 0.4),
      odd: weight(0.6),
      fail: weight(1),
      strange: weight(1),
      lateness: weight(0.4),
      hold: random() < 0.5 ? 0.3 * random() : 0,
      slow: random(),
      refuse: random() < 0.5 ? 0.6 * random() : 0.05,
      odd_kind: random() < 0.6 ? 0.5 * random() : 0,
    };
  }

  #pick<T>(list: readonly T[]): T {
    const one = list[Math.floor(this.#r() * list.length)];
    if (one === undefined) throw new Error("empty");
    return one;
  }
  #is(chance: number): boolean {
    return this.#r() < chance;
  }
  #newBox(id: string): Box {
    const box: Box = { id, copies: [], last: 0n, place: 0n, gaps: [] };
    this.#boxes.set(id, box);
    return box;
  }

  #put(dt: number, ev: Ev, more: Partial<Input> = {}): void {
    const hold = this.#is(this.#w.hold ?? 0) ? { hold: true } : {};
    const input: Input = { dt, ev, ...hold, ...more };
    this.inputs.push(input);
    this.play.put(input);
    for (; this.#seen < this.play.facts.length; this.#seen += 1) {
      const act = this.play.facts[this.#seen]?.[1];
      if (act === undefined) break;
      const verb = verbOf(act);
      if (act.kind === "call" && verb !== undefined) {
        const nth = this.#counts.get(verb) ?? 0;
        this.#counts.set(verb, nth + 1);
        this.#open.push({ verb, nth, act, tries: 0 });
      } else if (act.kind === "give") this.#hostOpen.push(this.#gives++);
      else if (act.kind === "save") {
        this.#saves += 1;
        this.#saveOpen = this.#saves - 1;
      } else if (act.kind === "whole") this.#isWhole = true;
      else if (act.kind === "end-presence" && this.#is(0.8))
        this.#put(this.#dt(), { k: "raw", event: { kind: "presence-ended" } });
    }
  }

  #dt(): number {
    if (this.#is(0.6)) return 0;
    return this.#pick([1, 10, 100, 250, 500, 1000, 2000]);
  }

  turn(): boolean {
    if (this.inputs.length === 0) {
      if (this.#is(0.1)) this.#put(0, { k: "raw", event: { kind: "time", isStarting: true } });
      this.#put(0, { k: "raw", event: { kind: "up" } });
      this.#isUp = true;
      return true;
    }
    if (this.play.spins) return false;
    if (this.#isEnding && ++this.#afterEnd > 25) return false;
    const w = this.#w;
    const options: [number, () => void][] = [
      [w.time ?? 0, () => this.#time()],
      [this.#open.length > 0 ? (w.answer ?? 0) * (this.#isUp ? 1 : 0.2) : 0, () => this.#answer()],
      [this.#lives.length > 0 ? (w.live ?? 0) : 0, () => this.#live()],
      [this.#hostOpen.length > 0 ? (w.word ?? 0) : 0, () => this.#word()],
      [w.beat ?? 0, () => this.#beat()],
      [w.store ?? 0, () => this.#store()],
      [w.restore ?? 0, () => this.#restore()],
      [w.swap ?? 0, () => this.#swap()],
      [w.log ?? 0, () => this.#newLog()],
      [w.gap ?? 0, () => this.#gap()],
      [w.hide ?? 0, () => this.#hide()],
      [w.again ?? 0, () => this.#again()],
      [w.place ?? 0, () => this.#place()],
      [w.breaks ?? 0, () => this.#breaks()],
      [w.rights ?? 0, () => this.#rights()],
      [w.regular ?? 0, () => this.#put(this.#dt(), { k: "raw", event: { kind: "beat" } })],
      [w.caps ?? 0, () => this.#caps()],
      [w.change ?? 0, () => this.#change()],
      [this.#saveOpen !== undefined ? (w.save ?? 0) : 0, () => this.#save()],
      [this.#isWhole ? (w.whole ?? 0) : 0, () => this.#whole()],
      [w.close ?? 0, () => this.#close()],
      [w.odd ?? 0, () => this.#odd()],
    ];
    let left = this.#r() * options.reduce((sum, [weight]) => sum + weight, 0);
    for (const [weight, act] of options) {
      left -= weight;
      if (weight > 0 && left < 0) {
        act();
        return true;
      }
    }
    return true;
  }

  #time(): void {
    const { at, now } = this.play;
    if (at !== undefined && at > now && this.#is(0.55)) {
      const to = at - now;
      const dt = this.#pick([to, to, to, to - 1, to + 1]);
      this.#put(dt, { k: "none" });
      return;
    }
    const dt = this.#pick([1, 999, 1000, 2000, 4999, 5000, 5000, 10_000, 30_000, 60_000, 120_000]);
    this.#put(dt, { k: "none" }, this.#is(this.#w.lateness ?? 0) ? { jump: true } : {});
  }

  #back(open: Open): number {
    return (this.#counts.get(open.verb) ?? 0) - 1 - open.nth;
  }

  #answer(): void {
    const at = this.#is(0.7) ? this.#open.length - 1 : Math.floor(this.#r() * this.#open.length);
    const open = this.#open[at];
    if (open === undefined) return;
    if (!this.#is(0.03)) this.#open.splice(at, 1);
    if (this.#is(0.12 * (this.#w.slow ?? 0))) return;
    const base = { verb: open.verb, back: this.#back(open) } as const;
    if (this.#is(0.05 * (this.#w.strange ?? 0))) {
      this.#put(this.#dt(), { k: "malformed", ...base });
      return;
    }
    const answer = this.#answerOf(open);
    this.#put(this.#dt(), { k: "answer", ...base, answer: { request_id: "r", ...answer } });
  }

  #refusal(): { refusal: { code: string; retry_after_ms?: number; mailbox_id?: string } } {
    const ms = this.#pick([500, 2000, 9000, 60_000]);
    return {
      refusal: this.#pick([
        { code: "unavailable", retry_after_ms: ms },
        { code: "unavailable", retry_after_ms: ms },
        { code: "unavailable", retry_after_ms: ms },
        { code: "unavailable" },
        { code: "bad_request" },
        { code: "strange_new" },
        { code: "no_list" },
        { code: "list_too_large" },
        { code: "other_mailbox", mailbox_id: this.#pick([...this.#boxes.keys()]) },
        { code: "other_mailbox" },
      ]),
    };
  }

  #answerOf({ verb, act }: Open): { result: unknown } | { refusal: unknown } {
    if (this.#is(0.12 * (this.#w.fail ?? 0) + 0.02)) return this.#refusal();
    const { request } = act;
    if (verb === "end")
      return this.#is(0.85) ? { result: { status: "ended" } } : { result: { status: "odd" } };
    if (request.verb === "list" && "add" in request.request)
      return { result: this.#listAnswer(request.request) };
    if (request.verb === "mail") {
      if (request.request.mailbox_id !== undefined && request.request.mailbox_id !== this.#box.id)
        return { refusal: { code: "other_mailbox", mailbox_id: this.#box.id } };
      return { result: this.#page(request.request) };
    }
    if (request.verb === "receipt") {
      const { mailbox_id, places, handled, gaps } = request.request;
      if (mailbox_id !== this.#box.id)
        return this.#is(0.5)
          ? { refusal: { code: "other_mailbox", mailbox_id: this.#box.id } }
          : { result: { mailbox_id: this.#box.id, log_id: this.#log, places: new Map() } };
      const spot = places.get(SESSION);
      if (spot !== undefined && spot.seq > this.#box.place && !this.#is(0.15))
        this.#box.place = spot.seq;
      if (handled !== null) this.#handled = handled;
      const names = gaps.map(({ since }) => since);
      this.#box.gaps = this.#box.gaps.filter(({ since }) => !names.includes(since));
      return {
        result: {
          mailbox_id,
          log_id: this.#log,
          places: this.#is(0.05)
            ? new Map()
            : new Map([[SESSION, this.#spot(this.#box.place)]]),
        },
      };
    }
    if (request.verb === "refuse" && request.request.mailbox_id !== this.#box.id)
      return { refusal: { code: "other_mailbox", mailbox_id: this.#box.id } };
    return { result: { status: this.#pick(["refused", "refused", "not_here"]) } };
  }

  #spot(seq: bigint): SessionPlace {
    const found = this.#box.copies.find(({ copy }) => copy.seq === seq)?.copy;
    return { seq, log_seq: found?.log_seq ?? seq * 10n, log_id: found?.log_id ?? this.#log };
  }

  #listAnswer(request: {
    base: { log_id: string; list_seq: bigint } | null;
    add: readonly string[];
    remove: readonly string[];
    whole: boolean;
    saved: readonly string[];
  }): unknown {
    if (this.#is(0.04 * (this.#w.strange ?? 0)))
      return this.#pick([{ status: "odd" }, { status: "ended" }, {}]);
    if (!request.whole && (!this.#isList || this.#is(0.04))) {
      this.#isList = false;
      return { status: "no_list" };
    }
    const { base } = request;
    const isSame =
      base !== null && base.log_id === this.#log && base.list_seq === this.#list.list_seq;
    if (this.#isList && !isSame && (base !== null || this.#is(0.6)))
      return { status: "changed", context_id: "c", list: this.#list };
    this.#isList = true;
    const later = this.#is(0.15) && request.add.length > 0 ? [this.#pick(request.add)] : [];
    const refused = this.#is(0.1) && request.add.length > 0 ? [this.#pick(request.add)] : [];
    const out = new Set([...request.remove, ...later, ...refused]);
    const topics = new Set(
      [...(request.whole ? [] : this.#list.topics), ...request.add].filter((t) => !out.has(t))
    );
    const taken = [...this.#list.taken_off]
      .map(([why, ts]) => [why, ts.filter((t) => !request.saved.includes(t))] as const)
      .filter(([, ts]) => ts.length > 0);
    this.#list = {
      ...this.#list,
      log_id: this.#log,
      list_seq: this.#list.list_seq + 1n,
      list_id: request.whole ? `list${this.#list.list_seq + 1n}` : this.#list.list_id,
      topics: [...topics],
      taken_off: new Map(taken),
    };
    return {
      status: "stored",
      list: this.#list,
      added: [],
      refused: refused.map((topic) => ({ topic, reason: "no" })),
      ...(later.length > 0 ? { later: { topics: later, retry_after_ms: 3000 } } : {}),
    };
  }

  #page(request: { after: ReadonlyMap<string, bigint>; reach?: bigint }): SessionMailPage {
    const box = this.#is(0.04 * (this.#w.strange ?? 0)) ? this.#pick([...this.#boxes.values()]) : this.#box;
    const from = request.after.get(SESSION) ?? box.place;
    const isBehind = this.#is(0.1);
    const known = isBehind && box.last > from ? box.last - 1n : box.last;
    const all = box.copies.filter(
      ({ copy, isHidden }) => !isHidden && copy.seq > from && copy.seq <= known
    );
    const most = this.#pick([1, 2, 5, 20, 20, 20]);
    const copies = all.slice(0, most).map(({ copy }) => copy);
    const isMore = all.length > copies.length;
    const waits = !isMore && (isBehind || this.#is(0.06));
    const end = isMore ? (copies.at(-1)?.seq ?? from) : known > from ? known : from;
    const strange = this.#is(0.05 * (this.#w.strange ?? 0));
    const spot = (seq: bigint) => {
      const found = box.copies.find(({ copy }) => copy.seq === seq)?.copy;
      return { seq, log_seq: found?.log_seq ?? seq * 10n, log_id: found?.log_id ?? this.#log };
    };
    return {
      mailbox_id: box.id,
      log_id: this.#log,
      through: strange ? new Map() : new Map([[SESSION, spot(end)]]),
      copies: strange ? [] : copies,
      gaps: [...box.gaps],
      given_again: [],
      more: isMore,
      ...(waits || strange ? { retry_after_ms: this.#pick([1000, 3000, 20_000]) } : {}),
      ...(request.after.size === 0 && this.#handled !== null
        ? { host_handled: this.#handled }
        : {}),
    };
  }

  #newCopy(id: string, log_seq: bigint): SessionMailCopy {
    const seq = this.#box.last + 1n;
    this.#box.last = seq;
    const name = {
      session: SESSION,
      seq,
      before: seq - 1n,
      log_id: this.#log,
      log_seq,
      list_seq: this.#list.list_seq,
      message_id: id,
    };
    const body = envelopeText(id);
    const base = {
      ...name,
      kind: "message" as const,
      first_at: 0,
      publication_digest: "a",
      publisher: "p",
      mention_dedupe_keys: new Map<string, string>(),
      origin_subject: `notifications.agent.ACME.${SESSION}`,
      origin_project: "ACME",
      body,
    };
    const mode = (value: unknown) =>
      JSON.stringify({ ...JSON.parse(body), payload: JSON.stringify({ delivery: { mode: value } }) });
    if (!this.#is(this.#w.odd_kind ?? 0)) return base;
    return this.#pick<SessionMailCopy>([
      { ...base, body: mode("steer") },
      { ...base, body: mode("btw") },
      { ...base, body: "{" },
      { ...base, body: JSON.stringify({ ...JSON.parse(body), format: 3 }) },
      { ...base, body: JSON.stringify({ ...JSON.parse(body), format: 1e30 }) },
      { ...base, origin_subject: agentInputSubject("acme", other, "instruction") },
      { ...name, kind: "newer_format", word: "future" },
      { ...name, kind: "unreadable", word: "message", fault: "publisher" },
      { ...name, kind: "project_removed", first_at: 0, origin_project: "ACME" },
    ]);
  }

  #store(id = `x${++this.#ids}`): void {
    this.#logSeq += 10n;
    const copy = this.#newCopy(id, this.#logSeq);
    this.#box.copies.push({ copy, isHidden: false });
    if (this.#is(0.75)) this.#lives.push({ mailbox_id: this.#box.id, copy });
  }

  #again(): void {
    const all = [...this.#boxes.values()].flatMap(({ copies }) => copies);
    if (all.length > 0) this.#store(this.#pick(all).copy.message_id);
  }

  #live(): void {
    const at = this.#is(0.85) ? 0 : Math.floor(this.#r() * this.#lives.length);
    const [live] = this.#lives.splice(at, 1);
    if (live === undefined || this.#is(0.1)) return;
    if (this.#is(0.03 * (this.#w.strange ?? 0))) {
      this.#put(this.#dt(), {
        k: "raw",
        event: {
          kind: "live-unreadable",
          own: this.#is(0.8),
          ...(this.#is(0.8) ? { mailbox: { id: live.mailbox_id, seq: live.copy.seq } } : {}),
        },
      });
      return;
    }
    const connection = this.#is(0.15) ? { connection: this.play.state.version - (this.#is(0.3) ? 1 : 0) } : {};
    this.#put(this.#dt(), {
      k: "raw",
      event: { kind: "live", own: !this.#is(0.02), live, ...connection },
    });
  }

  #word(): void {
    const at = this.#is(0.6) ? 0 : Math.floor(this.#r() * this.#hostOpen.length);
    const nth = this.#hostOpen[at];
    if (nth === undefined) return;
    const back = this.#gives - 1 - nth;
    if (!this.#is(0.03)) this.#hostOpen.splice(at, 1);
    if (this.#is(0.05)) {
      this.#put(this.#dt(), { k: "failure", back });
      return;
    }
    const refuse = this.#w.refuse ?? 0;
    const word = this.#is(refuse)
      ? this.#pick(["not-now", "not-now", "never", { never: "other_session" }] as const)
      : this.#pick(["handled", "handled", "handled-before"] as const);
    this.#put(this.#dt(), { k: "word", back, word });
  }

  #beat(): void {
    if (this.#fences === 0 || this.#is(0.3)) {
      this.#fences += 1;
      this.#put(0, { k: "fence" });
      if (this.#is(0.3)) return;
    }
    const back = this.#is(0.85) ? 0 : Math.floor(this.#r() * Math.min(4, this.#fences));
    const regular = this.#is(0.3) ? { regular: true } : {};
    if (this.#is(0.12)) {
      const mail = this.#is(0.6) ? { mail: { state: "unknown" as const, retry_after_ms: 3000 } } : {};
      this.#put(this.#dt(), { k: "beat", back, ...mail, ...regular });
      return;
    }
    const box = this.#is(0.05) ? this.#pick([...this.#boxes.values()]) : this.#box;
    this.#put(this.#dt(), {
      k: "beat",
      back,
      ...regular,
      mail: {
        state: "known",
        mailbox_id: box.id,
        log_id: this.#log,
        list_seq: this.#isList ? this.#list.list_seq : null,
        list_read: true,
        newest: this.#is(0.05) ? new Map() : new Map([[SESSION, box.last]]),
        taken_off: this.#list.taken_off,
        gaps: box.gaps.length > 0,
        given_again: false,
        replaces_wanted: false,
      },
    });
  }

  #restore(): void {
    const before = this.#box;
    this.#box = this.#newBox(`m${this.#boxes.size + 1}`);
    for (const { copy } of before.copies.slice(-3))
      if (this.#is(0.5)) this.#store(copy.message_id);
    if (this.#is(0.4)) this.#gap();
  }

  #swap(): void {
    this.#box = this.#pick([...this.#boxes.values()]);
  }

  #newLog(): void {
    this.#log = `l${Number(this.#log.slice(1)) + 1}`;
    this.#logSeq = 0n;
    this.#list = { ...this.#list, log_id: this.#log, list_seq: BigInt(this.#pick([1, 2, 5])) };
  }

  #gap(): void {
    const since = 100 + this.#ids++;
    const kind = this.#pick(["lost", "lost", "lost", "strange"]);
    this.#box.gaps.push({ kind, session: SESSION, mailbox_id: this.#box.id, since });
    if (this.#is(0.5)) {
      this.#box.last += 1n;
      if (this.#is(0.6))
        this.#lives.push({ mailbox_id: this.#box.id, copy: { kind: "gap", seq: this.#box.last } });
    }
  }

  #hide(): void {
    if (this.#box.copies.length === 0) return;
    const one = this.#pick(this.#box.copies);
    one.isHidden = !one.isHidden;
  }

  #place(): void {
    if (this.#is(0.5)) this.#box.place = BigInt(Math.floor(this.#r() * Number(this.#box.last)));
    else if (this.#box.place < this.#box.last) this.#box.place += 1n;
  }

  #breaks(): void {
    const isKept = this.#is(0.3);
    if (!this.#is(0.1)) this.#put(this.#dt(), { k: "raw", event: { kind: "down" } });
    this.#isUp = false;
    this.#version += 1;
    if (!isKept) this.#open = [];
    if (!this.#is(0.3)) this.#lives = [];
    if (this.#is(0.8)) {
      this.#put(this.#pick([0, 0, 1000, 5000]), { k: "raw", event: { kind: "up" } });
      this.#isUp = true;
    }
  }

  #rights(): void {
    this.#put(this.#dt(), {
      k: "raw",
      event: { kind: this.#pick(["rights", "rights", "no-rights"] as const) },
    });
    this.#open = [];
    this.#put(this.#pick([0, 1000]), { k: "raw", event: { kind: "up" } });
    this.#isUp = true;
  }

  #caps(): void {
    const capabilities = this.#pick([["steer"], ["btw"], [], ["steer", "btw"]]);
    this.#put(this.#dt(), { k: "raw", event: { kind: "capabilities", capabilities } });
  }

  #change(): void {
    if (this.#is(0.15)) {
      const reason = this.#pick(["lost", "no"]);
      const topic = this.#pick(TOPICS);
      const isTaken = this.#is(0.5);
      this.#list = {
        ...this.#list,
        list_seq: this.#list.list_seq + 1n,
        topics: isTaken
          ? this.#list.topics.filter((t) => t !== topic)
          : [...new Set([...this.#list.topics, topic])],
        taken_off: isTaken ? new Map([[reason, [topic]]]) : this.#list.taken_off,
      };
      return;
    }
    if (this.#is(0.1)) {
      this.#isList = false;
      return;
    }
    this.#changes += 1;
    this.#put(this.#dt(), {
      k: "raw",
      event: {
        kind: "changes",
        changes: [
          {
            id: `c${this.#changes}`,
            topic: this.#pick(TOPICS),
            kind: this.#pick(["follow", "follow", "unfollow"] as const),
          },
        ],
      },
    });
  }

  #save(): void {
    const nth = this.#saveOpen;
    if (nth === undefined) return;
    this.#saveOpen = undefined;
    const back = this.#is(0.03) ? this.#saves - nth : this.#saves - 1 - nth;
    this.#put(this.#dt(), { k: "save", ok: !this.#is(0.12), back });
  }

  #whole(): void {
    this.#isWhole = false;
    if (this.#is(0.15)) {
      this.#put(this.#dt(), { k: "raw", event: { kind: "whole-failed" } });
      return;
    }
    const words = this.#is(0.25)
      ? ("not-known" as const)
      : TOPICS.filter(() => this.#is(0.4)).map((topic) => ({
          id: `w${++this.#changes}`,
          topic,
          kind: "follow" as const,
        }));
    this.#put(this.#dt(), { k: "raw", event: { kind: "whole", words } });
  }

  #close(): void {
    const kind = this.#pick(["close", "end"] as const);
    const withinMs = this.#pick([0, 1000, 2000, 5000, 10_000, 30_000]);
    this.#isEnding = true;
    this.#put(this.#dt(), { k: "raw", event: { kind, withinMs } });
  }

  #odd(): void {
    const { play } = this;
    this.#put(
      this.#dt(),
      this.#pick<Ev>([
        { k: "raw", event: { kind: "presence-ended" } },
        { k: "raw", event: { kind: "malformed", call: play.state.calls + 3 } },
        { k: "word", back: Math.floor(this.#r() * 4), word: "handled" },
        { k: "save", ok: false, back: 0 },
        { k: "raw", event: { kind: "time" } },
      ])
    );
  }
}
