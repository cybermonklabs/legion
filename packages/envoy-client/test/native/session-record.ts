import type { SessionHandled, SessionMailPage } from "@legion/contracts/envoy-native";
import { isHostAsked } from "../../src/native/follows";
import { status } from "../../src/native/session";
import type {
  SessionGap,
  SessionNews,
  SessionWord,
  TopicChange,
} from "../../src/native/session-news";
import type { SessionUnder } from "../../src/native/session-rights";
import { ack, currentReceipt, type Rig, type RigOptions, withOptions } from "./session-bench";

/** What a host has on disk: only a write that ended counts, and a program that starts gets just this. */
export class SessionRecord {
  readonly saved: SessionNews[] = [];
  readonly handled = new Set<string>();
  /** The gaps that came with a list, as they went to disk with it. */
  readonly gaps: SessionGap[] = [];
  /** Notices that a write holds and that the agent has not seen. */
  owed: readonly SessionWord[] = [];
  /** The two times of `MailStatus` as they went to disk with what the agent has handled. */
  confirmed?: number;
  nothingMissingAt: ReadonlyMap<string, number> = new Map();
  /** When the host found that its record was lost. Mail can be missing from before that time too, so it stays for good. */
  recordLostAt?: number;
  /** When session mail was first opened, and in the same write whether mail can be missing from before that time. */
  first?: { readonly at: number; readonly isUncertain: boolean };
  canWrite = true;
  constructor(public options: RigOptions) {}

  start(now = 0, under?: SessionUnder): Rig {
    const listConfirmedAt = this.confirmed ?? this.recordLostAt ?? this.first?.at;
    const rig = withOptions({
      ...this.options,
      ...(listConfirmedAt === undefined ? {} : { listConfirmedAt }),
    });
    rig.now = now;
    return rig.event({ kind: "up", ...(under === undefined ? {} : { under }) }).run();
  }

  /** Opens session mail, whose first time is on disk before a call can go out. */
  open(now: number, isNewSession: boolean): Rig {
    this.#disk();
    this.first ??= { at: now, isUncertain: !isNewSession };
    return this.start(now);
  }

  lose(now: number): void {
    this.#disk();
    this.options = { changes: [], isNew: false, projectRecord: "lost" };
    this.owed = [];
    this.confirmed = undefined;
    this.first = undefined;
    this.recordLostAt = now;
  }

  /** The write of a message that the agent has handled. A program without a confirmation of its own keeps the saved one. */
  handle(rig: Rig, id: string): void {
    this.#disk();
    this.handled.add(id);
    const { listConfirmedAt, nothingMissingAt } = status(rig.state);
    this.confirmed = listConfirmedAt ?? this.confirmed;
    this.nothingMissingAt = new Map([...this.nothingMissingAt, ...nothingMissingAt]);
    rig.word(id, "handled");
  }

  change(rig: Rig, words: readonly TopicChange[]): void {
    this.options = { ...this.options, changes: [...this.options.changes, ...words] };
    rig.event({ kind: "changes", changes: words }).run();
  }

  whole(rig: Rig, words: readonly TopicChange[]): void {
    this.untilAsked(rig);
    const { changes } = this.options;
    const fresh = words.filter(({ id }) => !changes.some((old) => old.id === id));
    this.options = { ...this.options, changes: [...fresh, ...changes] };
    rig.event({ kind: "whole", words }).run();
  }

  untilAsked(rig: Rig): void {
    while (!isHostAsked(rig.state.follows) && rig.state.saving !== undefined) this.save(rig);
    if (rig.state.whole === undefined) throw new Error("the host is not asked for its list");
  }

  /** The write of an open `save`, of whose end the library has not heard. */
  write(rig: Rig): SessionNews {
    this.#disk();
    const act = rig.acts
      .slice()
      .reverse()
      .find((act) => act.kind === "save");
    if (act?.kind !== "save" || act.id !== rig.state.saving?.id) throw new Error("no save is open");
    const { news } = act;
    const {
      answered,
      changes: made = [],
      followsGone,
      gap,
      list,
      listWasAsked,
      listAskIsOver,
      takenOn,
      takenOff,
      projectRecord,
      notices = [],
    } = news;
    const isRemoved = (topic: string): boolean =>
      takenOff.some((off) => off.topic === topic && off.reason !== "changed_elsewhere");
    const savedList = list ?? this.options.savedList;
    this.options = {
      ...this.options,
      changes: [...made, ...this.options.changes]
        .filter(
          ({ id, topic, kind, wasFollowed }) =>
            !answered.includes(id) && !(kind === "follow" && wasFollowed && isRemoved(topic))
        )
        .map(({ wasFollowed, ...change }) =>
          wasFollowed && !takenOn.some(({ topic }) => topic === change.topic)
            ? { ...change, wasFollowed }
            : change
        ),
      ...(list === undefined ? {} : { isNew: false }),
      ...(savedList === undefined
        ? {}
        : {
            savedList: {
              at: savedList.at,
              topics: savedList.topics.filter((topic) => !followsGone && !isRemoved(topic)),
            },
          }),
      ...(listWasAsked ? { listWasAsked } : {}),
      ...(listAskIsOver || gap?.followsSlept ? { listWasAsked: false } : {}),
      ...(projectRecord === undefined ? {} : { projectRecord }),
    };
    this.owed = [...this.owed, ...notices];
    if (gap !== undefined) this.gaps.push(gap);
    this.saved.push(news);
    return news;
  }

  save(rig: Rig): SessionNews {
    const news = this.write(rig);
    const id = rig.state.saving?.id;
    if (id !== undefined) rig.event({ kind: "saved", id }).run();
    return news;
  }

  saveAll(rig: Rig): void {
    while (rig.state.saving !== undefined) this.save(rig);
  }

  saveGap(rig: Rig): void {
    const act = rig
      .given()
      .reverse()
      .find(({ item }) => item.kind === "gap");
    if (act?.item.kind !== "gap") throw new Error("no gap");
    rig.event({ kind: "word", call: act.call, word: "handled" }).run();
  }

  /** What the agent is shown now, each notice once. */
  show(): readonly string[] {
    const lines = this.owed.map((word) => {
      if (word.since === undefined) return "mail of the last 72 hours";
      const what = word.kind === "mail-may-be-missing" ? "mail" : word.project;
      return `${what} from ${this.#start(word.since)} to ${word.until}`;
    });
    this.owed = [];
    return lines;
  }

  told(): { readonly on: readonly string[]; readonly off: readonly string[] } {
    return {
      on: this.saved.flatMap(({ takenOn }) => takenOn.map(({ topic }) => topic)),
      off: this.saved.flatMap(({ takenOff }) => takenOff.map(({ topic }) => topic)),
    };
  }

  #start(since: number): string {
    const isUncertain =
      since === this.recordLostAt || (this.first?.isUncertain === true && since === this.first.at);
    return isUncertain ? `${since} or earlier` : `${since}`;
  }

  #disk(): void {
    if (!this.canWrite) throw new Error("no write");
  }
}

export class SessionMailbox {
  private handled: SessionHandled | null = null;

  receipt(rig: Rig): void {
    this.handled = currentReceipt(rig).handled ?? this.handled;
    ack(rig);
  }

  read(rig: Rig, mail: SessionMailPage): void {
    rig.answer("mail", {
      ...mail,
      ...(this.handled === null ? {} : { host_handled: this.handled }),
    });
  }
}
