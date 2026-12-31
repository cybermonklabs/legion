import type { ListCall } from "../../src/native/follows";
import type { NewsEntry } from "../../src/native/session-news";
import { BEAT, CALL, type Event, SAVE } from "./list-order-events";
import { ELSEWHERE } from "./list-order-host";
import { BACK, MARK_ENDS } from "./list-order-known";
import { ListLibrary } from "./list-order-library";

export interface BrokenList {
  readonly name: string;
  readonly statement: string;
  readonly Library: typeof ListLibrary;
  readonly order: readonly Event[];
}

type Answered = Parameters<ListLibrary["answer"]>;

class Splitter extends ListLibrary {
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

class Hasty extends ListLibrary {
  override answer(...[call, answer, , now]: Answered): void {
    super.answer(call, answer, undefined, now);
  }
}

class Repeater extends ListLibrary {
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

class Keeper extends ListLibrary {
  override saved(): void {}
}

class Mute extends ListLibrary {
  override get saves(): readonly NewsEntry[] {
    return super.saves.map(({ id, news }) => ({ id, news: { ...news, takenOn: [] } }));
  }
}

class Believer extends ListLibrary {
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

const withoutSaved = (call: ListCall | undefined): ListCall | undefined =>
  call === undefined ? undefined : { ...call, saved: [] };

class Forgetter extends ListLibrary {
  override offers(isAgain: boolean, now: number): ListCall | undefined {
    return withoutSaved(super.offers(isAgain, now));
  }

  override sends(isAgain: boolean, now: number): ListCall | undefined {
    return withoutSaved(super.sends(isAgain, now));
  }
}

export const BROKEN: readonly BrokenList[] = [
  {
    name: "saves the answer to a wish before the list that answers it",
    statement: "rule 7: a wish is told as answered before the list of its answer is saved",
    Library: Splitter,
    order: [...CALL, "the host follows u", ...CALL],
  },
  {
    name: "asks the host while the end of the mark is being saved",
    statement: "rule 9: the host is asked before the save that ends the mark has its result",
    Library: Hasty,
    order: [...MARK_ENDS, "the list is answered"],
  },
  {
    name: "tells a topic as back in each save until the first one is through",
    statement: "rule 10: a restored topic is told twice for one loss",
    Library: Repeater,
    order: [
      ...CALL,
      ...SAVE,
      "the log goes far back",
      ...BEAT,
      ...CALL,
      "the host gives its whole list",
      "another program follows u",
      "the service takes u off",
      ...BEAT,
    ],
  },
  {
    name: "keeps a save that the host has made",
    statement: "rule 10: a save stays behind by itself",
    Library: Keeper,
    order: CALL,
  },
  {
    name: "saves a topic that is back without a word",
    statement: "rule 10: a topic is back in the saved list without a word, or told without it",
    Library: Mute,
    order: [
      "the list is asked",
      "the service takes t off",
      ...BEAT,
      "the log gets another name, and the base still counts",
      ...BEAT,
      "t is open again, and another program follows it",
      "the list is judged",
      "the list is answered",
    ],
  },
  {
    name: "never says that the host has saved a removal, after a heartbeat from before that save",
    statement: 'rule 10: the next list after a save does not name its topic in "saved"',
    Library: Forgetter,
    order: [
      "the list is asked",
      "the list is judged",
      "the service takes t off",
      ...BEAT,
      BACK,
      "the save goes out",
      "a heartbeat goes out",
      "the heartbeat is judged",
      "the save succeeds",
      "the heartbeat is answered",
    ],
  },
  {
    name: "takes the answer to an older list for that to its sign-in",
    statement: "rule 13: an answer to a list that a sign-in has replaced is taken",
    Library: Believer,
    order: [
      ...CALL,
      "the host follows u",
      "the list is asked",
      "the list is judged",
      "the records of the session are restored",
      ...BEAT,
      "five seconds pass",
      "the list is asked once more",
      "the list is answered",
    ],
  },
];
