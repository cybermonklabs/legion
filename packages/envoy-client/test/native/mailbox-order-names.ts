export type Named = "none" | "perhaps" | "left" | "new";

interface Name {
  readonly at: number;
  again: number;
  readonly isNew: boolean;
  isOwed: boolean;
}

export class MailboxNames {
  heard = 0;
  readonly #open = new Map<string, Name>();
  readonly #left = new Set<string>();
  readonly #disproved = new Set<string>();

  get named(): Named {
    const owed = [...this.#open.values()].filter(({ isOwed }) => isOwed);
    if (owed.some(({ isNew }) => isNew)) return "new";
    if (owed.length > 0) return "left";
    return this.#open.size > 0 ? "perhaps" : "none";
  }

  follows(from: string | undefined, to: string | undefined): void {
    if (from !== undefined) this.#left.add(from);
    if (to !== undefined) this.#open.delete(to);
  }

  names(store: string, own: string | undefined, isWord: boolean): boolean {
    if (store === own) {
      for (const name of this.#open.values()) name.isOwed = false;
      return false;
    }
    this.heard += 1;
    const isLeft = this.#left.has(store);
    const isOwed = isWord && own !== undefined && (isLeft || !this.#disproved.has(store));
    const open = this.#open.get(store);
    if (open !== undefined && (open.isOwed || !isOwed)) {
      open.again = this.heard;
      return false;
    }
    const isNew = isOwed && !isLeft;
    this.#open.set(store, { at: this.heard, again: this.heard, isNew, isOwed });
    return isNew;
  }

  isDoubtful(store: string, heard: number): boolean {
    return [...this.#open].some(
      ([name, { again, isOwed }]) => again > heard && (name === store || !isOwed)
    );
  }

  settles(heard: number, own: string): void {
    for (const [store, name] of this.#open) {
      const isLater = store !== own && name.again > heard;
      if (isLater && name.at <= heard) name.isOwed = false;
      if (isLater) continue;
      this.#open.delete(store);
      if (name.isNew && store !== own) this.#disproved.add(store);
    }
  }
}
