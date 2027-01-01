import type { NativeClock } from "../../../src/native/clock";

const MOST_AT_ONCE = 10_000;

interface Due {
  readonly at: number;
  readonly order: number;
  readonly run: () => void;
  cancelled: boolean;
}

export class Timeline implements NativeClock {
  #now: number;
  readonly #settleTurns: number;
  #order = 0;
  #size = 0;
  readonly #heap: Due[] = [];

  constructor(start: number, settleTurns = 1) {
    this.#now = start;
    ((globalThis as { lines?: Timeline[] }).lines ??= []).push(this);
    this.#settleTurns = settleTurns;
  }

  now(): number {
    (globalThis as { spin?: (n: string, d?: () => unknown) => void }).spin?.("now", () => ({ now: this.#now }));
    return this.#now;
  }

  told(): string {
    return this.#heap.filter(({ cancelled }) => !cancelled).map((due) => { const { at, ms, from } = due as Due & { ms: number; from: string }; return `due in ${at - this.#now} of ${ms}\n${from}`; }).join("\n");
  }

  get waiting(): number {
    return this.#heap.filter(({ cancelled }) => !cancelled).length;
  }

  setTimer(ms: number, run: () => void): () => void {
    (globalThis as { spin?: (n: string, d?: () => unknown) => void }).spin?.("setTimer", () => ({ now: this.#now, ms, run: String(run).slice(0, 300) }));
    this.#order += 1;
    const due = { at: this.#now + Math.max(ms, 0), order: this.#order, run, cancelled: false, ms, from: new Error("timer").stack };
    this.#push(due);
    return () => {
      due.cancelled = true;
    };
  }

  async runUntil(end: number): Promise<void> {
    let atOnce = 0;
    for (let turn = 0; turn < this.#settleTurns; turn += 1) await null;
    for (;;) {
      const first = this.#heap[0];
      if (first === undefined || this.#size === 0 || first.at > end) break;
      this.#pop();
      (globalThis as { spin?: (n: string, d?: () => unknown) => void }).spin?.("runUntil", () => ({ now: this.#now, end, at: first.at, size: this.#size, run: String(first.run).slice(0, 300), next: this.#heap.slice(0, 6).map((d) => [d.at, d.cancelled, String(d.run).slice(0, 120)]) }));
      if (first.cancelled) continue;
      atOnce = first.at > this.#now ? 0 : atOnce + 1;
      if (atOnce > MOST_AT_ONCE) throw new Error(`the time stands still at ${first.at}`);
      this.#now = first.at;
      first.run();
      for (let turn = 0; turn < this.#settleTurns; turn += 1) await null;
    }
    this.#now = end;
  }

  #before(a: Due | undefined, b: Due | undefined): boolean {
    if (a === undefined || b === undefined) return a !== undefined;
    return a.at < b.at || (a.at === b.at && a.order < b.order);
  }

  #push(due: Due): void {
    const heap = this.#heap;
    let i = this.#size;
    this.#size += 1;
    while (i > 0) {
      const parent = (i - 1) >> 1;
      const above = heap[parent];
      if (above === undefined || this.#before(above, due)) break;
      heap[i] = above;
      i = parent;
    }
    heap[i] = due;
  }

  #pop(): void {
    const heap = this.#heap;
    this.#size -= 1;
    const last = heap[this.#size];
    heap.length = this.#size;
    if (this.#size === 0 || last === undefined) return;
    let i = 0;
    for (;;) {
      const left = 2 * i + 1;
      const child = this.#before(heap[left + 1], heap[left]) ? left + 1 : left;
      const below = heap[child];
      if (below === undefined || this.#before(last, below)) break;
      heap[i] = below;
      i = child;
    }
    heap[i] = last;
  }
}
