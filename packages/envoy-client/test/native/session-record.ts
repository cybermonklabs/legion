import type { SessionHandled, SessionMailPage } from "@legion/contracts/envoy-native";
import { isHostAsked, type SessionMailOptions } from "../../src/native/follows";
import type { SessionNews, TopicChange } from "../../src/native/session-news";
import { ack, currentReceipt, type Rig, withOptions } from "./session-bench";

export class SessionRecord {
  readonly saved: SessionNews[] = [];
  readonly handled = new Set<string>();
  constructor(public options: SessionMailOptions) {}

  start(): Rig {
    return withOptions(this.options).event({ kind: "up" }).run();
  }

  handle(rig: Rig, id: string): void {
    this.handled.add(id);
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

  save(rig: Rig): SessionNews {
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
      list,
      listWasAsked,
      listAskIsOver,
      takenOn,
      takenOff,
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
      ...(listAskIsOver ? { listWasAsked: false } : {}),
    };
    this.saved.push(news);
    rig.event({ kind: "saved", id: act.id }).run();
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

  told(): { readonly on: readonly string[]; readonly off: readonly string[] } {
    return {
      on: this.saved.flatMap(({ takenOn }) => takenOn.map(({ topic }) => topic)),
      off: this.saved.flatMap(({ takenOff }) => takenOff.map(({ topic }) => topic)),
    };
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
