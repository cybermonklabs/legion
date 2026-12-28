import { expect, test } from "bun:test";
import type { RoleMailCopy } from "@legion/contracts/envoy-native";
import {
  cut,
  ended,
  giveNext,
  HOST_CALLS_MAX,
  hold,
  lose,
  newHandOver,
  PUT_OFF_MS,
  pushed,
  readFailed,
  readWanted,
  startRead,
  takeAnswer,
  takePage,
} from "../native/hand-over";
import type { RoleWord } from "../native/host";

const RUNS = 1_500;
const NEVER = { never: { kind: "x" } } as const;
const DEFINITE: readonly RoleWord[] = ["handled", "handled-before", NEVER];

interface Stored {
  readonly mail: RoleMailCopy;
  readonly reads: "known" | "newer" | "broken";
  hidden: boolean;
  gone: boolean;
}

interface Open {
  readonly key: string;
  /** The place in the mailbox, or undefined for a gap. */
  readonly seq: bigint | undefined;
}

function source(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (Math.imul(state, 1_664_525) + 1_013_904_223) >>> 0;
    return state / 2 ** 32;
  };
}

/** A mailbox, a service that answers late and a host that puts things off, around one hand-over. What
 *  they do is drawn from the seed. `faults` names each promise that the hand-over breaks. */
class World {
  readonly faults: string[] = [];
  readonly #draw: () => number;
  readonly #page: number;
  readonly #mailbox: Stored[] = [];
  readonly #open = new Map<number, Open>();
  readonly #ending = new Map<string, Stored>();
  readonly #putOff = new Map<bigint, string>();
  readonly #saved = new Set<number>();
  #state = hold(newHandOver());
  #read:
    | {
        readonly after: bigint;
        readonly copies: readonly RoleMailCopy[];
        readonly more: boolean;
        readonly gap: number | null;
      }
    | undefined;
  #now = 0;
  #gap: number | null = null;
  #answeredAt = Number.NEGATIVE_INFINITY;
  #paused = false;

  constructor(seed: number) {
    this.#draw = source(seed * 2_654_435 + 1);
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

  /** `rough` steps store, cut, lose, put off and fail; the others only bring things to their end. */
  #step(rough: boolean): void {
    const drawn = this.#draw();
    if (drawn < 0.33) this.#answer(rough);
    else if (drawn < 0.48) this.#settle();
    else if (drawn < 0.58) this.#startRead();
    else if (drawn < 0.68) this.#takePage();
    else if (rough && drawn < 0.8) this.#store();
    else if (rough && drawn < 0.83) this.#failRead();
    else if (rough && drawn < 0.87) this.#cut();
    else if (rough && drawn < 0.9) this.#lose();
    else if (rough && drawn < 0.92) this.#gap = (this.#gap ?? 0) + 1;
    else this.#now += Math.floor(this.#draw() * 4_000);
    if (this.#draw() < 0.7) this.#give();
  }

  #store(): void {
    for (let left = 1 + Math.floor(this.#draw() * 7); left > 0; left -= 1) {
      const seq = this.#mailbox.length + 1;
      const reads = this.#draw();
      this.#mailbox.push({
        mail: { copy: `m${seq}`, seq: BigInt(seq) } as RoleMailCopy,
        reads: reads < 0.08 ? "broken" : reads < 0.16 ? "newer" : "known",
        hidden: this.#draw() < 0.25,
        gone: false,
      });
    }
    if (this.#draw() < 0.8) this.#state = pushed(this.#state);
  }

  #startRead(): void {
    if (this.#read !== undefined || readWanted(this.#state) === undefined) return;
    const { state, after } = startRead(this.#state);
    this.#state = state;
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
    const taken = takePage(
      this.#state,
      read.after,
      { result: "page", next: end, more: read.more, gap_at: read.gap, copies: read.copies },
      (mail) => {
        const { reads } = this.#stored(mail.copy);
        return reads === "broken" ? NEVER : reads;
      }
    );
    this.#state = taken.state;
    for (const { copy } of taken.refusals) this.#end(copy);
    for (const [seq, copy] of this.#putOff) {
      const passed = seq > read.after && (seq <= end || !read.more);
      if (passed && !read.copies.some((mail) => mail.copy === copy)) this.#putOff.delete(seq);
    }
  }

  #failRead(): void {
    if (this.#read === undefined) return;
    this.#state = readFailed(this.#state, this.#read.after);
    this.#read = undefined;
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
    this.#ending.clear();
    this.#state = lose(this.#state);
    const handledElsewhere = this.#draw() < 0.5;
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
    const seq = this.#open.get(call)?.seq;
    for (const [other, { seq: at }] of [...this.#open].reverse()) {
      const later = seq === undefined || at === undefined ? other > call : at > seq;
      if (later) this.#say(other, "not-now");
    }
    this.#say(call, "not-now");
  }

  #say(call: number, word: RoleWord): void {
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
      if (open.seq !== undefined && held) this.#putOff.set(open.seq, open.key);
    } else if (open.seq === undefined) this.#saved.add(Number(open.key));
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
      const seq = item.kind === "gap" ? undefined : item.mail.seq;
      if ([...this.#open.values()].some((open) => open.key === key))
        this.faults.push(`${key} is open twice`);
      if (this.#ending.has(key)) this.faults.push(`${key} is given while its end has no answer`);
      if (this.#paused && this.#now < this.#answeredAt + PUT_OFF_MS)
        this.faults.push(`${key} comes too soon`);
      for (const [at, copy] of this.#putOff) {
        if (seq !== undefined && at < seq) this.faults.push(`${key} comes before ${copy}`);
      }
      if (seq !== undefined) this.#putOff.delete(seq);
      this.#paused = false;
      this.#open.set(call, { key, seq });
      if (this.#open.size > HOST_CALLS_MAX) this.faults.push("too many calls are open");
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

test("random sequences break no promise to the host, and all mail is handled in the end", () => {
  const broken = Array.from({ length: RUNS }, (_, seed) => ({
    seed,
    faults: new World(seed).play().faults,
  }));
  expect(broken.filter(({ faults }) => faults.length > 0).slice(0, 3)).toEqual([]);
});
