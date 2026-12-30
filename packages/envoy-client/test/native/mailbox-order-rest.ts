import type { SessionMailPage } from "@legion/contracts/envoy-native";

const DAY_MS = 24 * 60 * 60_000;

interface Rest {
  readonly from: number;
  readonly to: number;
  readonly isMore: boolean;
}

function restOf({ more, retry_after_ms: ms }: SessionMailPage, now: number): Rest {
  if (ms === undefined) return { from: 0, to: 0, isMore: more };
  const [from, to] = [ms, ms * 1.25].map((wait) => now + Math.min(wait, DAY_MS));
  return { from, to, isMore: true };
}

/**
 * What the last page left. No read may go before `from`, and one that is owed goes by `to`. Of two answers to one
 * reading the library can go by either, so what they leave is unsure.
 */
export class PageRest {
  #rest: Rest = { from: 0, to: 0, isMore: false };
  #isUnsure = false;

  get kind(): "none" | "unsure" | "stands" {
    if (this.#isUnsure) return "unsure";
    return this.#rest.isMore ? "stands" : "none";
  }

  clears(): void {
    this.#rest = { from: 0, to: 0, isMore: false };
    this.#isUnsure = false;
  }

  takes(page: SessionMailPage, now: number): void {
    this.#rest = restOf(page, now);
    this.#isUnsure = false;
  }

  doubts(page: SessionMailPage, now: number): void {
    const next = restOf(page, now);
    const from = Math.min(this.#rest.from, next.from);
    this.#rest = { ...this.#rest, from, to: Math.max(this.#rest.to, next.to) };
    this.#isUnsure = true;
  }

  doubtsOld(page: SessionMailPage, now: number): void {
    if (!page.more && page.retry_after_ms === undefined) return;
    this.#rest = { ...this.#rest, to: Math.max(this.#rest.to, restOf(page, now).to) };
    this.#isUnsure = true;
  }

  restarts(isFirm: boolean): void {
    this.#rest = { ...this.#rest, from: isFirm ? this.#rest.from : 0, isMore: false };
    this.#isUnsure = false;
  }

  holds(now: number): "yes" | "perhaps" | "no" {
    if (now >= this.#rest.to) return "no";
    return now < this.#rest.from ? "yes" : "perhaps";
  }
}
