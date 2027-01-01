import { normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import { expandSubscriptionTopics } from "../transport";

export function endedTopics(
  named: readonly string[],
  isAsked: (topic: string) => boolean
): readonly string[] {
  const names = new Set(named.map(normalizeSubscriptionTopic));
  return expandSubscriptionTopics(named).filter((topic) => names.has(topic) || !isAsked(topic));
}

export function noLongerFollowed(
  topics: readonly string[],
  isFollowed: (topic: string) => boolean
): readonly string[] {
  return topics.filter((topic) => !topicForms(topic).some((form) => isFollowed(form)));
}

interface AddedFollows {
  readonly requested: readonly string[];
  readonly followedBefore: ReadonlySet<string>;
  readonly fresh: readonly string[];
}

export class FollowedTopics extends Set<string> {
  readonly #asked = new Set<string>();

  follow(named: readonly string[], inbox: string): AddedFollows {
    const requested = expandSubscriptionTopics(named);
    const followedBefore = new Set(requested.filter((topic) => topic === inbox || this.has(topic)));
    const fresh = requested.filter((topic) => !followedBefore.has(topic));
    for (const topic of fresh) this.add(topic);
    return { requested, followedBefore, fresh };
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
    return endedTopics(named, (topic) => this.#asked.has(topic));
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
