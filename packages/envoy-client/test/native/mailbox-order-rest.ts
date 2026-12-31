import type { SessionMailPage } from "@legion/contracts/envoy-native";

const DAY_MS = 24 * 60 * 60_000;

interface Wait {
  readonly store: string;
  readonly read: number;
  readonly heardAt: number;
  readonly from: number;
  readonly to: number;
}

export type Hold = "yes" | "perhaps" | "no";

export class PageRest {
  isMore = false;
  #waits: readonly Wait[] = [];
  #newest = 0;

  takes(page: SessionMailPage): void {
    this.isMore = page.more || page.retry_after_ms !== undefined;
  }

  hears(page: SessionMailPage, own: string | undefined, read: number, now: number): void {
    const { mailbox_id: store, retry_after_ms: ms } = page;
    const isOwn = own === undefined || store === own;
    if (!isOwn && read <= this.#newest) return;
    if (this.#waits.some((one) => one.store !== store && one.read > read)) return;
    if (store === own) this.#newest = Math.max(this.#newest, read);
    this.#waits = this.#waits.filter((one) => one.store === store);
    if (ms === undefined) return;
    const [from, to] = [ms, ms * 1.25].map((wait) => now + Math.min(wait, DAY_MS));
    if (from === undefined || to === undefined) return;
    this.#waits = [...this.#waits, { store, read, heardAt: now, from, to }];
  }

  names(store: string, sentAt: number): void {
    this.#waits = this.#waits.filter((one) => one.store === store || sentAt <= one.heardAt);
  }

  follows(store: string | undefined, read: number): void {
    this.isMore = false;
    this.#newest = read;
    this.#waits = this.#waits.filter((one) => one.store === store);
  }

  holds(now: number): Hold {
    if (this.#waits.some(({ from }) => now < from)) return "yes";
    return this.#waits.some(({ to }) => now < to) ? "perhaps" : "no";
  }

  isOfOther(own: string | undefined): boolean {
    return this.#waits.some(({ store }) => store !== own);
  }
}
