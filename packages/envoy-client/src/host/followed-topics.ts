import { normalizeSubscriptionTopic } from "@legion/contracts";
import { expandSubscriptionTopics } from "../transport";

export class FollowedTopics extends Set<string> {
  readonly #asked = new Set<string>();

  asked(): readonly string[] {
    return [...this.#asked];
  }

  ask(named: Iterable<string>): boolean {
    const before = this.#asked.size;
    for (const topic of named) {
      const full = normalizeSubscriptionTopic(topic);
      if (this.has(full)) this.#asked.add(full);
    }
    return this.#asked.size > before;
  }

  endedBy(named: readonly string[]): readonly string[] {
    const names = new Set(named.map(normalizeSubscriptionTopic));
    return expandSubscriptionTopics(named).filter(
      (topic) => names.has(topic) || !this.#asked.has(topic)
    );
  }

  unask(topic: string): boolean {
    return this.#asked.delete(topic);
  }

  override delete(topic: string): boolean {
    this.#asked.delete(topic);
    return super.delete(topic);
  }

  override clear(): void {
    this.#asked.clear();
    super.clear();
  }
}
