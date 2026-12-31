import { normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import { removalTopics } from "./removals";

export class FollowedTopics extends Set<string> {
  readonly #asked = new Set<string>();
  readonly #isAskedElsewhere: (topic: string) => boolean;

  constructor(
    topics?: Iterable<string>,
    isAskedElsewhere: (topic: string) => boolean = () => false
  ) {
    super(topics);
    this.#isAskedElsewhere = isAskedElsewhere;
  }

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
    const names = new Set(named.map(normalizeSubscriptionTopic).flatMap(topicForms));
    return removalTopics(named).filter((topic) => names.has(topic) || !this.#isAsked(topic));
  }

  #isAsked(topic: string): boolean {
    return topicForms(topic).some((form) => this.#asked.has(form) || this.#isAskedElsewhere(form));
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
