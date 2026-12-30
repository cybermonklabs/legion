import type { Finding, Statement, Truth } from "../judging";
import { type Lane, mostOf } from "./lanes";

export const AT_ONCE_MS = 1_000;

/** Something that has to happen at once, or once `after` has come. Another `key` is another matter. */
export interface Due {
  readonly statement: Statement;
  readonly key: string;
  readonly after?: number;
  /** The kind of call that has to go for it, which can have to wait. */
  readonly lane?: Lane;
  readonly text: string;
}

export type DueRule = () => Due | undefined;

export type Report = (statement: Statement, half: Finding["half"], text: string) => void;

interface Watched {
  readonly rule: DueRule;
  key: string | undefined;
  since: number;
  isLate: boolean;
}

/** Watches what is due, and finds each thing that is still due when its time is over. */
export class Dues {
  readonly #truth: Truth;
  readonly #report: Report;
  readonly #watched: Watched[] = [];
  #wakeAt = Number.POSITIVE_INFINITY;
  #cancel = (): void => undefined;

  constructor(truth: Truth, report: Report) {
    this.#truth = truth;
    this.#report = report;
  }

  watch(rule: DueRule): void {
    this.#watched.push({ rule, key: undefined, since: 0, isLate: false });
  }

  check(): void {
    const now = this.#truth.now();
    let next = Number.POSITIVE_INFINITY;
    for (const one of this.#watched) {
      const due = one.rule();
      if (due === undefined) {
        one.key = undefined;
        continue;
      }
      if (one.key !== due.key) {
        one.key = due.key;
        one.since = now;
        one.isLate = false;
      }
      const wait = due.lane === undefined ? 0 : mostOf(due.lane);
      const from = Math.max(one.since, due.after ?? 0);
      const end = Math.max(from, wait) + AT_ONCE_MS;
      if (now <= end) next = Math.min(next, end + 1);
      else if (!one.isLate) {
        one.isLate = true;
        const isHeld = now < (due.lane?.secondUntil ?? 0);
        const statement = isHeld ? "first answer" : wait > from ? "waits" : due.statement;
        this.#report(statement, "has to", due.text);
      }
    }
    if (next === this.#wakeAt) return;
    this.#cancel();
    this.#wakeAt = next;
    if (next === Number.POSITIVE_INFINITY) return;
    this.#cancel = this.#truth.after(next - now, () => {
      this.#wakeAt = Number.POSITIVE_INFINITY;
      this.check();
    });
  }
}
