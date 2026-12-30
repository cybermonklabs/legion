import type { NewsEntry, SessionNews, TopicChange } from "../../src/native/session-news";
import { FIRST_WRITE, OWN, T, TOPICS } from "./list-order-service";

export const ELSEWHERE = "changed_elsewhere";

type SavedList = NonNullable<SessionNews["list"]>;

export interface Disk {
  readonly changes: readonly TopicChange[];
  readonly isNew: boolean;
  readonly listWasAsked: boolean;
  readonly savedList?: SavedList;
}

/** The topics that a move put on the list: the one kind of return that `saved` can name. */
export const movedOn = ({ takenOn }: SessionNews): readonly string[] =>
  takenOn.filter(({ reason }) => reason === "move").map(({ topic }) => topic);

export function takenOffByService({ takenOff }: SessionNews): readonly string[] {
  return takenOff.filter(({ reason }) => reason !== ELSEWHERE).map(({ topic }) => topic);
}

export class ListHost {
  #disk: Disk = {
    changes: [],
    isNew: false,
    listWasAsked: false,
    savedList: {
      topics: [T],
      leavesOut: [],
      at: { logId: "l1", listSeq: 2_000_010n, write: FIRST_WRITE },
    },
  };
  #follows = new Set<string>([T]);
  #queue: (NewsEntry | "whole")[] = [];
  #ids = 0;
  #whole?: readonly TopicChange[] | "not-known";

  get disk(): Disk {
    return this.#disk;
  }
  get follows(): ReadonlySet<string> {
    return this.#follows;
  }
  get saving(): NewsEntry | undefined {
    return this.#queue.find((one) => one !== "whole");
  }

  starts(disk: Disk): void {
    this.#disk = disk;
    this.#queue = [];
    this.#whole = undefined;
  }

  startsNew(): void {
    this.#follows.clear();
    this.starts({ changes: [], isNew: true, listWasAsked: false });
  }

  wants(topic: string, kind: TopicChange["kind"]): TopicChange | undefined {
    if (this.#whole !== undefined) return undefined;
    const word = this.#word(topic, kind);
    this.#disk = { ...this.#disk, changes: [...this.#disk.changes, word] };
    return word;
  }

  isAsked(): void {
    if (!this.#queue.includes("whole")) this.#queue.push("whole");
  }

  gives(isKnown: boolean): readonly TopicChange[] | "not-known" | undefined {
    if (this.#queue[0] !== "whole") return undefined;
    if (this.#whole === undefined) this.preparesWhole(isKnown);
    const words = this.#whole;
    this.#whole = undefined;
    this.#queue.shift();
    return words;
  }

  preparesWhole(isKnown: boolean): boolean {
    if (this.#queue[0] !== "whole" || this.#whole !== undefined) return false;
    if (!isKnown) {
      this.#follows = new Set(this.#disk.savedList?.topics);
      this.#whole = "not-known";
      return true;
    }
    const words = [...TOPICS, OWN].flatMap((topic) => {
      const waiting = this.#waiting(topic);
      if (waiting !== undefined) return waiting.kind === "follow" ? [waiting] : [];
      return this.#follows.has(topic) ? [this.#word(topic, "follow")] : [];
    });
    const { changes } = this.#disk;
    const made = words.filter((word) => !changes.includes(word));
    this.#disk = { ...this.#disk, changes: [...made, ...changes] };
    this.#whole = words;
    return true;
  }

  putsOff(): boolean {
    if (this.#whole !== undefined || this.#queue.length < 2 || this.#queue[0] !== "whole")
      return false;
    this.#queue.shift();
    this.isAsked();
    return true;
  }

  gets(entry: NewsEntry): void {
    this.#queue.push(entry);
  }

  fails(): NewsEntry | undefined {
    const [first] = this.#queue;
    if (first === undefined || first === "whole") return undefined;
    this.#queue.shift();
    return first;
  }

  saves(): NewsEntry | undefined {
    const entry = this.fails();
    if (entry !== undefined) this.#writes(entry.news);
    return entry;
  }

  #writes(news: SessionNews): void {
    const { answered, changes: made = [], takenOff, takenOn, refused } = news;
    const list = news.list ?? this.#disk.savedList;
    const off = takenOffByService(news);
    const back = takenOn.map(({ topic }) => topic);
    const isOver = ({ id, topic, kind, wasFollowed }: TopicChange): boolean =>
      answered.includes(id) || (kind === "follow" && wasFollowed === true && off.includes(topic));
    const done = this.#disk.changes.filter(({ id }) => answered.includes(id));
    this.#disk = {
      ...this.#disk,
      changes: [...made, ...this.#disk.changes]
        .filter((wish) => !isOver(wish))
        .map((wish) => unmarked(wish, back)),
      ...(list === undefined
        ? {}
        : { savedList: without(list, news.followsGone ? list.topics : off) }),
      ...(news.list === undefined ? {} : { isNew: false }),
      ...(news.listWasAsked ? { listWasAsked: true } : {}),
      ...(news.listAskIsOver ? { listWasAsked: false } : {}),
    };
    if (news.followsGone) this.#follows.clear();
    for (const { topic, kind } of done)
      if (kind === "follow") this.#follows.add(topic);
      else this.#follows.delete(topic);
    for (const { topic } of [...takenOff, ...refused]) this.#follows.delete(topic);
    for (const topic of back) this.#follows.add(topic);
  }

  #waiting(topic: string): TopicChange | undefined {
    return this.#disk.changes.filter((wish) => wish.topic === topic).at(-1);
  }

  #word(topic: string, kind: TopicChange["kind"]): TopicChange {
    const waiting = this.#waiting(topic);
    const isMarked =
      kind === "follow" &&
      (waiting === undefined
        ? this.#follows.has(topic) && !this.#disk.isNew
        : waiting.wasFollowed === true);
    this.#ids += 1;
    return { id: `w${this.#ids}`, topic, kind, ...(isMarked ? { wasFollowed: true } : {}) };
  }
}

function without(list: SavedList, off: readonly string[]): SavedList {
  return {
    at: list.at,
    topics: list.topics.filter((topic) => !off.includes(topic)),
    leavesOut: list.leavesOut.filter(({ topic }) => !off.includes(topic)),
  };
}

export function unmarked(
  { wasFollowed, ...wish }: TopicChange,
  told: readonly string[]
): TopicChange {
  return wasFollowed && !told.includes(wish.topic) ? { ...wish, wasFollowed } : wish;
}
