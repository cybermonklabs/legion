import type { TopicChange } from "../../src/native/host";
import type { OldSide } from "./readme-session-move";
import type { RecordedHost } from "./recorded-host";

/** The old path: its topics, and the mail that it gives to a host which has started it. */
export class OldPath implements OldSide {
  topics: readonly string[] = [];
  isOn = false;
  readonly #unread = new Map<string, string>();

  constructor(readonly host: RecordedHost) {}

  handling(id: string): Promise<void> | undefined {
    return this.host.handling(id);
  }

  start(changes: readonly TopicChange[]): void {
    for (const { topic, kind } of changes) {
      const others = this.topics.filter((one) => one !== topic);
      this.topics = kind === "follow" ? [...others, topic] : others;
    }
    this.host.changes = [];
    this.host.topics = this.topics;
    this.isOn = true;
    for (const [id, text] of this.#unread) this.#give(id, text);
  }

  stop(): void {
    this.isOn = false;
  }

  /** A message to a topic, or to the session itself. */
  send(id: string, text: string, topic?: string): void {
    if (topic !== undefined && !this.topics.includes(topic)) return;
    this.#unread.set(id, text);
    if (this.isOn) this.#give(id, text);
  }

  get unread(): readonly string[] {
    return [...this.#unread.keys()];
  }

  #give(id: string, text: string): void {
    const going = this.host.handling(id) ?? this.host.take(id, text);
    void going.then(() => {
      if (this.isOn) this.#unread.delete(id);
    });
  }
}
