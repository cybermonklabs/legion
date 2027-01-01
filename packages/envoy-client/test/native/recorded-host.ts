import type {
  HostWord,
  RoleGiven,
  SessionGiven,
  SessionMailHost,
  SessionMailNotice,
  SessionMailOptions,
  SessionNews,
  TopicChange,
} from "../../src/native/host";

type Saved = Pick<SessionMailOptions, "savedList" | "pathChangeSaved" | "listWasAsked">;

/** A host whose record outlives the program. Nothing in it is saved while `isStuck`. */
export class RecordedHost implements SessionMailHost {
  isStuck = false;
  holds = false;
  saved: Saved = {};
  readonly shown: string[] = [];
  readonly told: string[] = [];
  readonly notices: SessionMailNotice[] = [];
  readonly #handled = new Set<string>();
  readonly #open = new Map<
    string,
    { readonly promise: Promise<void>; readonly resolve: () => void }
  >();
  #asked = 0;

  constructor(
    public topics: readonly string[],
    public changes: readonly TopicChange[] = []
  ) {}

  options(listConfirmedAt: number): SessionMailOptions {
    return { changes: this.changes, listConfirmedAt, isNew: false, ...this.saved };
  }

  give = async (item: RoleGiven | SessionGiven): Promise<void> => {
    if (item.kind !== "message") throw new Error(`no ${item.kind} was planned`);
    const { message_id } = item.mail;
    const answer: (word: HostWord) => void = item.answer;
    if (this.#handled.has(message_id)) return answer("handled-before");
    await this.take(message_id, item.envelope.payload_summary);
    answer("handled");
  };

  /** One message, by whichever path it comes. */
  async take(id: string, text: string): Promise<void> {
    if (this.#handled.has(id)) return;
    this.shown.push(text);
    if (this.holds) {
      const ends = Promise.withResolvers<void>();
      this.#open.set(id, ends);
      await ends.promise;
    }
    this.#handled.add(id);
  }

  handling(id: string): Promise<void> | undefined {
    return this.#open.get(id)?.promise;
  }

  finish(): void {
    for (const { resolve } of this.#open.values()) resolve();
    this.#open.clear();
  }

  tell(): void {}

  tellSession(notice: SessionMailNotice): void {
    this.notices.push(notice);
  }

  save = async (news: SessionNews): Promise<void> => {
    if (this.isStuck) return new Promise(() => {});
    const { answered, changes = [], list, pathChangeSaved, listWasAsked, listAskIsOver } = news;
    this.changes = [...changes, ...this.changes].filter(({ id }) => !answered.includes(id));
    if (list !== undefined) this.topics = list.topics;
    this.saved = {
      ...this.saved,
      ...(list === undefined ? {} : { savedList: list }),
      ...(pathChangeSaved === undefined ? {} : { pathChangeSaved }),
      ...(listWasAsked || listAskIsOver || news.gap?.followsSlept
        ? { listWasAsked: listWasAsked === true }
        : {}),
    };
    this.told.push(
      ...news.takenOn.map(({ topic, reason }) => `${topic} on: ${reason}`),
      ...news.takenOff.map(({ topic, reason }) => `${topic} off: ${reason}`),
      ...news.refused.map(({ topic, reason }) => `${topic} refused: ${reason}`)
    );
  };

  wholeList = async (): Promise<readonly TopicChange[]> => {
    const newest = new Map(this.changes.map((change) => [change.topic, change]));
    const topics = new Set([...this.topics, ...newest.keys()]);
    const whole = [...topics].flatMap((topic): readonly TopicChange[] => {
      const waiting = newest.get(topic);
      if (waiting !== undefined) return waiting.kind === "follow" ? [waiting] : [];
      this.#asked += 1;
      return [{ id: `whole-${this.#asked}`, topic, kind: "follow", wasFollowed: true }];
    });
    this.changes = [...this.changes, ...whole.filter(({ topic }) => !newest.has(topic))];
    return whole;
  };
}
