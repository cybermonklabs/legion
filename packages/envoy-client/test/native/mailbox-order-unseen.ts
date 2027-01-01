import type { Duty, Question } from "./mailbox-order-statements";

export interface Word {
  readonly store: string;
  readonly id: string;
  readonly seq: bigint;
  readonly moment: number;
  readonly isSure: boolean;
  readonly isAway: boolean;
  /** @internal A gap that only a dropped page has named: it holds its number, and no read has to go for it. */
  readonly isOfPage?: boolean;
  readonly isRead: boolean;
  readonly isFree: boolean;
}

export interface Words {
  readonly unseen: bigint | undefined;
  readonly doubtful: bigint | undefined;
  readonly missed: (number: bigint) => bigint;
  readonly ahead: Duty;
}

export function lowest(numbers: readonly bigint[]): bigint | undefined {
  return numbers.reduce<bigint | undefined>(
    (first, seq) => (first === undefined || seq < first ? seq : first),
    undefined
  );
}

export class UnseenWords {
  #words: readonly Word[] = [];

  hears(heard: Omit<Word, "isRead" | "isFree">): void {
    const { store, id, seq } = heard;
    const others = this.#words.filter(
      (word) => word.store !== store || word.id !== id || word.seq !== seq
    );
    this.#words = [...others, { ...heard, isRead: false, isFree: false }];
  }

  ends(id: string): void {
    this.#words = this.#words.filter((word) => word.id !== id);
  }

  goesOver(
    store: string,
    { id: moment, after = -1n }: Question,
    through: bigint,
    ending: (id: string, isCovered: boolean) => "over" | "free" | "none"
  ): void {
    this.#words = this.#words.flatMap((word) => {
      if (word.store !== store) return [word];
      const isRead = word.moment < moment;
      const isCovered = isRead && word.seq > after && word.seq <= through;
      const end = ending(word.id, isCovered);
      if (end === "over") return [];
      return [{ ...word, isRead: word.isRead || isRead, isFree: word.isFree || end === "free" }];
    });
  }

  ahead(store: string, isUnseen: (word: Word) => boolean): Duty {
    const ahead = this.#words.filter(
      (word) =>
        word.store === store && word.isAway && !word.isOfPage && !word.isRead && !word.isFree
    );
    if (ahead.some(isUnseen)) return "must";
    return ahead.length > 0 ? "may" : "must not";
  }

  first(store: string, holds: (word: Word) => boolean): bigint | undefined {
    const held = this.#words.filter((word) => word.store === store && holds(word));
    return lowest(held.map(({ seq }) => seq));
  }

  missed(store: string, number: bigint, isUnseen: (word: Word) => boolean): bigint {
    return this.#words
      .filter(
        (word) => word.store === store && !word.isAway && !word.isOfPage && isUnseen(word)
      )
      .reduce((highest, { seq }) => (seq > highest && seq <= number ? seq : highest), 0n);
  }
}
