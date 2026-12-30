import type { SessionMailPage } from "@legion/contracts/envoy-native";

const DAY_MS = 24 * 60 * 60_000;

interface Wait {
  readonly from: number;
  readonly to: number;
}

export type Hold = "yes" | "perhaps" | "no";

export class PageRest {
  readonly #waits = new Map<string, Wait>();
  isMore = false;

  takes(page: SessionMailPage, now: number): void {
    this.isMore = page.more || page.retry_after_ms !== undefined;
    this.waits(page, now);
  }

  waits({ mailbox_id: store, retry_after_ms: ms }: SessionMailPage, now: number): void {
    if (ms === undefined) return;
    const { from = 0, to = 0 } = this.#waits.get(store) ?? {};
    this.#waits.set(store, {
      from: Math.max(from, now + Math.min(ms, DAY_MS)),
      to: Math.max(to, now + Math.min(ms * 1.25, DAY_MS)),
    });
  }

  follows(store: string | undefined): void {
    this.isMore = false;
    for (const named of this.#waits.keys()) if (named !== store) this.#waits.delete(named);
  }

  holds(store: string | undefined, now: number): Hold {
    const waits = [...this.#waits].filter(([named]) => store === undefined || named === store);
    if (waits.some(([, { from }]) => now < from)) return "yes";
    return waits.some(([, { to }]) => now < to) ? "perhaps" : "no";
  }
}
