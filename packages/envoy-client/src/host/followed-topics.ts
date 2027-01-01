import { normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import { expandSubscriptionTopics } from "../transport";

export const removalTopics = (topics: readonly string[]): readonly string[] =>
  expandSubscriptionTopics(topics.map(normalizeSubscriptionTopic).flatMap(topicForms));

export function endedTopics(
  named: readonly string[],
  isAsked: (topic: string) => boolean
): readonly string[] {
  const names = new Set(named.map(normalizeSubscriptionTopic).flatMap(topicForms));
  return removalTopics(named).filter(
    (topic) => names.has(topic) || !topicForms(topic).some((form) => isAsked(form))
  );
}

export interface LastAsks {
  at(topic: string): number | undefined;
  newest(topic: string): number | undefined;
  own(topic: string): number | undefined;
  goesAlong(topic: string): boolean;
}

export const NO_ASKS: LastAsks = {
  at: () => undefined,
  newest: () => undefined,
  own: () => undefined,
  goesAlong: () => false,
};

export function keptByName(
  asked: Iterable<string>,
  goesAlong: LastAsks["goesAlong"]
): (topic: string) => boolean {
  const names = new Set(asked);
  return (topic) =>
    goesAlong(topic) &&
    topicForms(normalizeSubscriptionTopic(topic)).some((form) => names.has(form));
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
  readonly #asked = new Map<string, number>();
  readonly #isAskedElsewhere: (topic: string) => boolean;

  constructor(
    topics?: Iterable<string>,
    isAskedElsewhere: (topic: string) => boolean = () => false
  ) {
    super(topics);
    this.#isAskedElsewhere = isAskedElsewhere;
  }

  follow(named: readonly string[], inbox: string): AddedFollows {
    const requested = expandSubscriptionTopics(named);
    const followedBefore = new Set(requested.filter((topic) => topic === inbox || this.has(topic)));
    const fresh = requested.filter((topic) => !followedBefore.has(topic));
    for (const topic of fresh) this.add(topic);
    return { requested, followedBefore, fresh };
  }

  asked(): readonly string[] {
    return [...this.#asked.keys()];
  }

  ask(named: Iterable<string>, turn = 0): boolean {
    const before = this.#asked.size;
    for (const topic of named) {
      const full = normalizeSubscriptionTopic(topic);
      if (this.has(full)) this.#asked.set(full, Math.max(turn, this.#asked.get(full) ?? 0));
    }
    return this.#asked.size > before;
  }

  endedBy(named: readonly string[]): readonly string[] {
    return endedTopics(named, (topic) => this.#asked.has(topic) || this.#isAskedElsewhere(topic));
  }

  unask(topic: string, before = Number.POSITIVE_INFINITY): boolean {
    return (this.#asked.get(topic) ?? before) < before && this.#asked.delete(topic);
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
