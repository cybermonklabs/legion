import { expect, test } from "bun:test";
import type { RoleMailCopy } from "@legion/contracts/envoy-native";
import { KNOWN } from "../../test/native/envelope-text";
import { randomFrom } from "../../test/native/random";
import {
  cut,
  drop,
  ended,
  giveNext,
  hold,
  lose,
  newHandOver,
  pushed,
  readWanted,
  startRead,
  takeAnswer,
  takePage,
} from "../native/hand-over";
import type { HostWord } from "../native/host";
import { HOST_CALLS_MAX, PUT_OFF_MS } from "../native/row";

const RUNS = 1_500;
const FIRST_GAP = 1_000;
const NEVER = "never" as const;
const DEFINITE: readonly HostWord[] = ["handled", "handled-before", NEVER];

type Mail = RoleMailCopy & { readonly mailbox: number };

interface Stored {
  mail: Mail;
  readonly reads: "known" | "newer" | "broken";
  hidden: boolean;
  gone: boolean;
}

interface Open {
  readonly key: string;
  readonly mail: Mail | undefined;
}

interface Shown {
  readonly at: number;
  held: ReadonlySet<string>;
}

class World {
  readonly faults: string[] = [];
  readonly #take: typeof takePage;
  readonly #draw: () => number;
  readonly #page: number;
  readonly #mailbox: Stored[] = [];
  readonly #open = new Map<number, Open>();
  readonly #ending = new Map<string, Stored>();
  readonly #putOff = new Map<string, Mail>();
  readonly #saved = new Set<number>();
  readonly #shown: Shown[] = [];
  readonly #dropped = new Set<string>();
  #state = hold(newHandOver());
  #read:
    | {
        readonly after: bigint;
        readonly copies: readonly Mail[];
        readonly more: boolean;
        readonly gap: number | null;
      }
    | undefined;
  #now = 0;
  #gap: number | null = null;
  #losses = 0;
  #seq = 0;
  #answeredAt = Number.NEGATIVE_INFINITY;
  #paused = false;

  constructor(seed: number, take = takePage) {
    this.#take = take;
    this.#draw = randomFrom(seed * 2_654_435 + 1);
    this.#page = [2, 5, 30][seed % 3] ?? 2;
  }

  play(): this {
    for (let step = 0; step < 120 && this.faults.length === 0; step += 1) this.#step(true);
    for (let step = 0; step < 4_000 && this.faults.length === 0; step += 1) {
      if (step % 400 === 0) this.#state = pushed(this.#state);
      this.#step(false);
    }
    const left = this.#visible().filter((stored) => stored.reads !== "newer");
    if (left.length > 0) this.faults.push(`${left[0]?.mail.copy} never handled`);
    if (this.#gap !== null && !this.#saved.has(this.#gap)) this.faults.push("the gap never saved");
    return this;
  }

  #step(rough: boolean): void {
    const drawn = this.#draw();
    if (drawn < 0.33) this.#answer(rough);
    else if (drawn < 0.48) this.#settle();
    else if (drawn < 0.58) this.#startRead();
    else if (drawn < 0.68) this.#takePage();
    else if (rough && drawn < 0.8) this.#store();
    else if (rough && drawn < 0.87) this.#cut();
    else if (rough && drawn < 0.9) this.#lose();
    else if (rough && drawn < 0.91) this.#gap = this.#laterGap();
    else if (rough && drawn < 0.94) this.#loseMailbox();
    else this.#now += Math.floor(this.#draw() * 4_000);
    if (this.#draw() < 0.7) this.#give();
  }

  #store(): void {
    for (let left = 1 + Math.floor(this.#draw() * 7); left > 0; left -= 1) {
      const reads = this.#draw();
      this.#mailbox.push({
        mail: this.#numbered(`m${this.#mailbox.length + 1}`),
        reads: reads < 0.08 ? "broken" : reads < 0.16 ? "newer" : "known",
        hidden: this.#draw() < 0.25,
        gone: false,
      });
    }
    if (this.#draw() < 0.8) this.#state = pushed(this.#state);
  }

  #numbered(copy: string): Mail {
    this.#seq += 1;
    return { copy, seq: BigInt(this.#seq), mailbox: this.#losses } as Mail;
  }

  #loseMailbox(): void {
    const comesBack = this.#draw() < 0.5 ? 0 : 0.6;
    this.#losses += 1;
    this.#seq = 0;
    this.#gap = this.#draw() < 0.7 ? this.#laterGap() : Math.floor(this.#draw() * FIRST_GAP);
    for (const stored of this.#mailbox) {
      stored.gone = this.#draw() >= comesBack;
      if (!stored.gone) stored.mail = this.#numbered(stored.mail.copy);
    }
  }

  #laterGap(): number {
    return Math.max(this.#gap ?? 0, FIRST_GAP) + 1;
  }

  #startRead(): void {
    if (this.#read !== undefined || readWanted(this.#state) === undefined) return;
    const { state, after } = startRead(this.#state);
    this.#state = state;
    if (after === 0n) this.#dropped.clear();
    const left = this.#visible().filter(({ mail }) => mail.seq > after);
    this.#read = {
      after,
      copies: left.slice(0, this.#page).map(({ mail }) => mail),
      more: left.length > this.#page,
      gap: this.#gap,
    };
  }

  #takePage(): void {
    const read = this.#read;
    if (read === undefined) return;
    this.#read = undefined;
    const end = read.copies.at(-1)?.seq ?? read.after;
    const before = this.#state;
    const isNews = this.#show(read.gap);
    const held = this.#held();
    if (isNews && read.after !== 0n)
      for (const { copy } of read.copies) if (!held.has(copy)) this.#dropped.add(copy);
    const taken = this.#take(
      before,
      read.after,
      { result: "page", next: end, more: read.more, gap_at: read.gap, copies: read.copies },
      (mail) => {
        const { reads } = this.#stored(mail.copy);
        return { broken: { never: { kind: "unreadable" } }, known: KNOWN, newer: { newer: 2 } }[
          reads
        ];
      }
    );
    this.#state = taken.state;
    if (read.after !== 0n && !isNews && !before.owed && taken.state.owed)
      this.faults.push("a page is dropped for a gap that was shown before");
    for (const { copy } of taken.refusals) this.#end(copy);
    for (const [copy, { seq }] of this.#putOff) {
      const passed = seq > read.after && (seq <= end || !read.more);
      if (passed && !read.copies.some((mail) => mail.copy === copy)) this.#putOff.delete(copy);
    }
  }

  #held(): ReadonlySet<string> {
    return new Set(this.#state.entries.map(({ key }) => key));
  }

  #show(at: number | null): boolean {
    const held = this.#held();
    for (const shown of this.#shown)
      shown.held = new Set([...shown.held].filter((key) => held.has(key)));
    if (at === null || this.#shown.some((shown) => shown.at === at)) return false;
    this.#shown.push({ at, held });
    return true;
  }

  #cut(): void {
    this.#read = undefined;
    this.#putOff.clear();
    this.#state = cut(this.#state);
    for (const stored of this.#mailbox) if (this.#draw() < 0.05) stored.hidden = !stored.hidden;
  }

  #lose(): void {
    this.#read = undefined;
    this.#putOff.clear();
    const handledElsewhere = this.#draw() < 0.5;
    if (handledElsewhere) this.#ending.clear();
    this.#state = handledElsewhere ? drop(this.#state) : lose(this.#state);
    for (const stored of this.#visible())
      if (handledElsewhere && this.#draw() < 0.3) stored.gone = true;
    for (const call of [...this.#open.keys()].reverse()) {
      if (this.#draw() < 0.4) this.#say(call, this.#draw() < 0.8 ? "not-now" : "handled");
    }
    this.#state = hold(this.#state);
  }

  #answer(rough: boolean): void {
    const calls = [...this.#open.keys()];
    const call = calls[Math.floor(this.#draw() * calls.length)];
    if (call === undefined) return;
    if (!rough || this.#draw() < 0.7) {
      this.#say(call, DEFINITE[Math.floor(this.#draw() * DEFINITE.length)] ?? "handled");
      return;
    }
    for (const other of [...this.#open.keys()].reverse()) {
      if (other > call) this.#say(other, "not-now");
    }
    this.#say(call, "not-now");
  }

  #say(call: number, word: HostWord): void {
    const open = this.#open.get(call);
    if (open === undefined) return;
    this.#open.delete(call);
    this.#answeredAt = this.#now;
    const held = this.#state.held;
    const taken = takeAnswer(this.#state, call, word, this.#now);
    this.#state = taken.state;
    if (taken.end !== undefined) this.#end(taken.end.copy);
    if (word === "not-now") {
      this.#paused = true;
      if (open.mail !== undefined && held) this.#putOff.set(open.key, open.mail);
    } else if (open.mail === undefined) this.#saved.add(Number(open.key));
  }

  #settle(): void {
    const [copy] = this.#ending.keys();
    if (copy === undefined) return;
    this.#ending.delete(copy);
    this.#stored(copy).gone = true;
    this.#state = ended(this.#state, copy);
  }

  #give(): void {
    for (;;) {
      const next = giveNext(this.#state, this.#now);
      this.#state = next.state;
      if (next.give === undefined) return;
      const { call, item } = next.give;
      const key = item.kind === "gap" ? String(item.at) : item.mail.copy;
      const mail = item.kind === "gap" ? undefined : (item.mail as Mail);
      if ([...this.#open.values()].some((open) => open.key === key))
        this.faults.push(`${key} is open twice`);
      if (this.#ending.has(key)) this.faults.push(`${key} is given while its end has no answer`);
      if (this.#paused && this.#now < this.#answeredAt + PUT_OFF_MS)
        this.faults.push(`${key} comes too soon`);
      if (this.#dropped.has(key)) this.faults.push(`${key} is given from a page with a new gap`);
      this.#checkOrder(key, mail);
      this.#putOff.delete(key);
      this.#paused = false;
      this.#open.set(call, { key, mail });
      if (this.#open.size > HOST_CALLS_MAX) this.faults.push("too many calls are open");
    }
  }

  #checkOrder(key: string, mail: Mail | undefined): void {
    const isLeft = new Set(
      this.#state.entries.filter(({ place }) => place.kind !== "open").map((entry) => entry.key)
    );
    const from = this.#shown.findIndex(({ at }) => String(at) === key);
    for (const [index, { at, held }] of this.#shown.entries()) {
      const isAfter = mail !== undefined ? !held.has(key) : from >= index;
      if (!isAfter) continue;
      for (const copy of held)
        if (isLeft.has(copy)) this.faults.push(`${key} comes before ${copy}`);
      if (mail !== undefined && isLeft.has(`gap ${at}`))
        this.faults.push(`${key} comes before the gap ${at}`);
    }
    if (mail === undefined) return;
    const since = (copy: string) => this.#shown.filter(({ held }) => !held.has(copy)).length;
    for (const [copy, { mailbox, seq }] of this.#putOff) {
      const isSameRead = since(copy) === since(key) && mailbox === mail.mailbox;
      if (isSameRead && seq < mail.seq) this.faults.push(`${key} comes before ${copy}`);
    }
  }

  #end(copy: string): void {
    if (this.#ending.has(copy)) this.faults.push(`${copy} ends twice`);
    this.#ending.set(copy, this.#stored(copy));
  }

  #visible(): Stored[] {
    return this.#mailbox.filter((stored) => !stored.gone && !stored.hidden);
  }

  #stored(copy: string): Stored {
    const found = this.#mailbox.find(({ mail }) => mail.copy === copy);
    if (found === undefined) throw new Error(`no copy ${copy}`);
    return found;
  }
}

const BROKEN: readonly {
  readonly how: string;
  readonly fault: RegExp;
  readonly take: typeof takePage;
}[] = [
  {
    how: "gives the page that shows a new gap and then reads from the start",
    fault: /^m\d+ is given from a page with a new gap$/,
    take: (state, after, page, read) => {
      const given = takePage(state, after, { ...page, gap_at: null }, read);
      const again = takePage(given.state, after, page, read);
      return { ...again, refusals: [...given.refusals, ...again.refusals] };
    },
  },
  {
    how: "drops each page until the host has saved the gap",
    fault: /^a page is dropped for a gap that was shown before$/,
    take: (state, after, page, read) => {
      const isUnsaved =
        after !== 0n && state.entries.some(({ key }) => key === `gap ${page.gap_at}`);
      return takePage(isUnsaved ? { ...state, owed: true } : state, after, page, read);
    },
  },
  {
    how: "takes a gap of an earlier time than another for one that was shown",
    fault: /^m\d+ is given from a page with a new gap$/,
    take: (state, after, page, read) => {
      const isEarlier = [...state.shownGaps].some((at) => at > (page.gap_at ?? 0));
      return takePage(state, after, { ...page, gap_at: isEarlier ? null : page.gap_at }, read);
    },
  },
  {
    how: "sorts by number across the loss",
    fault: /^m\d+ comes before m\d+$/,
    take: (state, after, page, read) =>
      takePage({ ...state, heldAtGap: new Set() }, after, page, read),
  },
];

test.each(BROKEN)("random sequences find a library that $how", ({ fault, take }) => {
  const isFound = (seed: number) =>
    new World(seed, take).play().faults.some((one) => fault.test(one));
  expect(Array.from({ length: RUNS }, (_, seed) => seed).some(isFound)).toBe(true);
});

test("random sequences break no promise to the host, and all mail is handled in the end", () => {
  const broken = Array.from({ length: RUNS }, (_, seed) => ({
    seed,
    faults: new World(seed).play().faults,
  }));
  expect(broken.filter(({ faults }) => faults.length > 0).slice(0, 3)).toEqual([]);
});
