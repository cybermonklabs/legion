import type { ListCall } from "../../src/native/follows";
import type { NewsEntry, SessionNews, TopicChange } from "../../src/native/session-news";
import { ELSEWHERE } from "./list-order-host";
import { ListLibrary } from "./list-order-library";
import type { Answer, KnownMail } from "./list-order-service";

type Answered = Parameters<ListLibrary["answer"]>;

export class Splitter extends ListLibrary {
  readonly #told = new Set<number>();

  override get saves(): readonly NewsEntry[] {
    return super.saves.flatMap(({ id, news }) => {
      const rest = { id: 2 * id, news: { ...news, answered: [] } };
      if (news.list === undefined || news.answered.length === 0) return [{ id: 2 * id, news }];
      const { answered, refused } = news;
      const word = { answered, refused: [], takenOff: [], takenOn: [] };
      const first = { id: 2 * id - 1, news: word };
      return this.#told.has(first.id)
        ? [rest]
        : [first, { ...rest, news: { ...rest.news, refused } }];
    });
  }

  override saved(id: number): void {
    if (id % 2 === 0) super.saved(id / 2);
    else this.#told.add(id);
  }
}

export class Hasty extends ListLibrary {
  override answer(...[call, answer, , now]: Answered): void {
    super.answer(call, answer, undefined, now);
  }
}

export class Repeater extends ListLibrary {
  override get saves(): readonly NewsEntry[] {
    const [first, ...later] = super.saves;
    if (first === undefined) return [];
    const back = first.news.takenOn.filter(({ reason }) => reason === ELSEWHERE);
    return [
      first,
      ...later.map(({ id, news }) => ({
        id,
        news: { ...news, takenOn: [...news.takenOn, ...back] },
      })),
    ];
  }
}

export class Keeper extends ListLibrary {
  override saved(): void {}
}

export class Mute extends ListLibrary {
  override get saves(): readonly NewsEntry[] {
    return super.saves.map(({ id, news }) => ({ id, news: { ...news, takenOn: [] } }));
  }
}

export class Believer extends ListLibrary {
  #newest?: ListCall;

  override sends(isAgain: boolean, now: number): ListCall | undefined {
    const call = super.sends(isAgain, now);
    this.#newest = call ?? this.#newest;
    return call;
  }

  override answer(...[call, ...rest]: Answered): void {
    super.answer(this.#newest ?? call, ...rest);
  }
}

export const sending = (change: (call: ListCall) => ListCall): typeof ListLibrary =>
  class extends ListLibrary {
    override offers(isAgain: boolean, now: number): ListCall | undefined {
      const call = super.offers(isAgain, now);
      return call === undefined ? undefined : change(call);
    }

    override sends(isAgain: boolean, now: number): ListCall | undefined {
      const call = super.sends(isAgain, now);
      return call === undefined ? undefined : change(call);
    }
  };

export const saving = (change: (news: SessionNews) => SessionNews): typeof ListLibrary =>
  class extends ListLibrary {
    override get saves(): readonly NewsEntry[] {
      return super.saves.map(({ id, news }) => ({ id, news: change(news) }));
    }
  };

export const hearing = (change: (answer: Answer) => Answer): typeof ListLibrary =>
  class extends ListLibrary {
    override answer(...[call, answer, ...rest]: Answered): void {
      super.answer(call, change(answer), ...rest);
    }
  };

const FAR = 1_000_000;
const NO_NEWS: SessionNews = { answered: [], refused: [], takenOff: [], takenOn: [] };

export class Dropper extends ListLibrary {
  override change(words: readonly TopicChange[]): void {
    super.change(words.filter(({ wasFollowed }) => wasFollowed !== true));
  }
}

export class NewFollower extends ListLibrary {
  override change(words: readonly TopicChange[]): void {
    super.change(words.map((word) => ({ ...word, wasFollowed: true as const })));
  }
}

export class Joiner extends ListLibrary {
  override get saves(): readonly NewsEntry[] {
    const [first, second, ...rest] = super.saves;
    if (first?.news.changes === undefined || second === undefined) return super.saves;
    const { changes, gap } = first.news;
    const news = { ...second.news, changes, ...(gap === undefined ? {} : { gap }) };
    return [{ id: second.id, news }, ...rest];
  }

  override saved(id: number): void {
    for (const save of super.saves) if (save.id <= id) super.saved(save.id);
  }
}

export class Parter extends ListLibrary {
  readonly #told = new Set<number>();

  override get saves(): readonly NewsEntry[] {
    return super.saves.flatMap(({ id, news: { gap, ...news } }) => {
      const rest = { id: 2 * id, news };
      if (gap === undefined || this.#told.has(2 * id - 1)) return [rest];
      return [{ id: 2 * id - 1, news: { ...NO_NEWS, gap } }, rest];
    });
  }

  override saved(id: number): void {
    if (id % 2 === 0) super.saved(id / 2);
    else this.#told.add(id);
  }
}

export class Presumer extends ListLibrary {
  readonly #followed = new Set<string>();

  override change(words: readonly TopicChange[]): void {
    for (const { topic, kind } of words) if (kind === "follow") this.#followed.add(topic);
    super.change(words);
  }

  override get saves(): readonly NewsEntry[] {
    return super.saves.map(({ id, news }) => {
      const takenOn = news.takenOn.filter(({ topic }) => !this.#followed.has(topic));
      return { id, news: { ...news, takenOn } };
    });
  }
}

export class Promiser extends ListLibrary {
  override get saves(): readonly NewsEntry[] {
    const on = new Set<string>();
    return super.saves.map(({ id, news }) => {
      const takenOff = news.takenOff.filter(({ topic }) => !on.has(topic));
      for (const { topic } of news.takenOn) on.add(topic);
      return { id, news: { ...news, takenOff } };
    });
  }
}

export class Warner extends ListLibrary {
  #gap: SessionNews["gap"];

  override get saves(): readonly NewsEntry[] {
    return super.saves.map(({ id, news }) => {
      this.#gap = news.gap ?? this.#gap;
      const isAgain = news.list !== undefined && this.#gap !== undefined;
      return { id, news: isAgain ? { ...news, gap: this.#gap } : news };
    });
  }
}

export class FirstWordKeeper extends ListLibrary {
  #first?: Extract<Answer, { readonly status: "no_list" }>;

  override answer(...[call, answer, ...rest]: Answered): void {
    const isNone = typeof answer === "object" && answer.status === "no_list";
    this.#first = isNone ? (this.#first ?? answer) : undefined;
    super.answer(call, this.#first ?? answer, ...rest);
  }
}

export class NumberReader extends ListLibrary {
  #list?: { readonly list_seq: bigint; readonly write: string };

  override answer(...[call, answer, ...rest]: Answered): void {
    if (typeof answer === "object" && "list" in answer) this.#list = answer.list;
    super.answer(call, answer, ...rest);
  }

  override heartbeat(sent: Parameters<ListLibrary["heartbeat"]>[0], mail: KnownMail): void {
    const isOwn = mail.list_seq === this.#list?.list_seq;
    super.heartbeat(sent, isOwn ? { ...mail, list_write: this.#list?.write ?? null } : mail);
  }
}

export class Marker extends ListLibrary {
  #mark?: number;

  override answer(...[call, answer, ...rest]: Answered): void {
    super.answer(call, answer, ...rest);
    if (call.whole && typeof answer === "object" && answer.status === "no_list")
      this.#mark = (super.saves.at(-1)?.id ?? FAR) + 0.5;
  }

  override get saves(): readonly NewsEntry[] {
    if (this.#mark === undefined) return super.saves;
    return [...super.saves, { id: this.#mark, news: { ...NO_NEWS, listWasAsked: true } }];
  }

  override saved(id: number): void {
    if (id === this.#mark) this.#mark = undefined;
    else super.saved(id);
  }
}

export class MoveNamer extends ListLibrary {
  #moved: readonly string[] = [];

  override get saves(): readonly NewsEntry[] {
    const saves = super.saves;
    for (const { news } of saves) {
      const moved = news.takenOn.filter(({ reason }) => reason === "move");
      if (moved.length > 0) this.#moved = moved.map(({ topic }) => topic);
    }
    return saves;
  }

  override sends(isAgain: boolean, now: number): ListCall | undefined {
    const call = super.sends(isAgain, now);
    return call === undefined || call.start
      ? call
      : { ...call, saved: [...new Set([...call.saved, ...this.#moved])] };
  }

  override offers(isAgain: boolean, now: number): ListCall | undefined {
    const call = super.offers(isAgain, now);
    return call === undefined || call.start
      ? call
      : { ...call, saved: [...new Set([...call.saved, ...this.#moved])] };
  }
}

export class Newcomer extends ListLibrary {
  #added: readonly string[] = [];

  override answer(...[call, answer, ...rest]: Answered): void {
    this.#added = typeof answer === "object" && answer.status === "stored" ? answer.added : [];
    super.answer(call, answer, ...rest);
  }

  override get saves(): readonly NewsEntry[] {
    return super.saves.map(({ id, news }) => ({
      id,
      news:
        news.list === undefined
          ? news
          : { ...news, takenOn: this.#added.map((topic) => ({ topic, reason: "move" as const })) },
    }));
  }
}

export class Nagger extends ListLibrary {
  #refused: SessionNews["refused"] = [];

  override answer(...[call, answer, ...rest]: Answered): void {
    this.#refused = typeof answer === "object" && answer.status === "stored" ? answer.refused : [];
    super.answer(call, answer, ...rest);
  }

  override get saves(): readonly NewsEntry[] {
    return super.saves.map(({ id, news }) => ({
      id,
      news: news.list === undefined ? news : { ...news, refused: this.#refused },
    }));
  }
}

export class OnceTeller extends ListLibrary {
  readonly #told = new Map<string, number>();

  override get saves(): readonly NewsEntry[] {
    return super.saves.map(({ id, news }) => {
      for (const { topic } of news.refused) if (!this.#told.has(topic)) this.#told.set(topic, id);
      const refused = news.refused.filter(({ topic }) => this.#told.get(topic) === id);
      return { id, news: { ...news, refused } };
    });
  }
}

export class Rusher extends ListLibrary {
  #isGiven = false;
  #isHasty = false;

  override whole(...args: Parameters<ListLibrary["whole"]>): void {
    this.#isGiven = true;
    super.whole(...args);
  }

  override answer(...[call, answer, ...rest]: Answered): void {
    if (typeof answer === "object" && answer.status === "stored") {
      this.#isHasty = call.whole && !this.#isGiven;
      if (call.whole) this.#isGiven = false;
    }
    super.answer(call, answer, ...rest);
  }

  override offers(isAgain: boolean, now: number): ListCall | undefined {
    return super.offers(isAgain, this.#isHasty ? Infinity : now);
  }

  override sends(isAgain: boolean, now: number): ListCall | undefined {
    return super.sends(isAgain, this.#isHasty ? Infinity : now);
  }
}

export const waiting = (until: (older: number, newer: number) => number): typeof ListLibrary =>
  class extends ListLibrary {
    readonly #ends = new Map<string, number>();
    readonly #holds = new Map<string, number>();

    override answer(...[call, answer, saving, now]: Answered): void {
      super.answer(call, answer, saving, now);
      if (typeof answer !== "object" || answer.status !== "stored") return;
      const { topics, retry_after_ms } = answer.later ?? { topics: [], retry_after_ms: 0 };
      const newer = now + Math.max(1_000, retry_after_ms) * 1.25;
      for (const topic of topics) {
        const older = this.#ends.get(topic) ?? now;
        if (older > now) this.#holds.set(topic, until(older, newer));
        this.#ends.set(topic, newer);
      }
    }

    override offers(isAgain: boolean, now: number): ListCall | undefined {
      const call = super.offers(isAgain, now);
      const isHeld = call?.changes.some(({ topic }) => now < (this.#holds.get(topic) ?? now));
      return isHeld ? undefined : call;
    }

    override sends(isAgain: boolean, now: number): ListCall | undefined {
      return this.offers(isAgain, now) === undefined ? undefined : super.sends(isAgain, now);
    }
  };

export const withoutStay = (answer: Answer): Answer => {
  if (typeof answer !== "object") return answer;
  if (answer.status === "no_list") return { status: "no_list", last_write: answer.last_write };
  if (!("list" in answer)) return answer;
  const { came_by: _stay, ...list } = answer.list;
  return { ...answer, list };
};
