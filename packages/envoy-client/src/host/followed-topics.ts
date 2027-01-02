import { normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import { pullRequestFollowBase, pullRequestLifecycleBase } from "../pull-request-view";
import { expandSubscriptionTopics } from "../transport";

export const removalTopics = (topics: readonly string[]): readonly string[] =>
  expandSubscriptionTopics(topics.map(normalizeSubscriptionTopic).flatMap(topicForms));

const safelyExpanded = (topic: string): readonly string[] => {
  try {
    return expandSubscriptionTopics([topic]);
  } catch (error) {
    if (error instanceof TypeError) return [];
    throw error;
  }
};

export function endedTopics(
  named: readonly string[],
  isAsked: (topic: string) => boolean,
  followed: Iterable<string> = []
): readonly string[] {
  const names = new Set(named.map(normalizeSubscriptionTopic).flatMap(topicForms));
  const leaving = removalTopics(named);
  const gone = new Set(leaving);
  const addedByStaying = new Set(
    [...followed]
      .map(normalizeSubscriptionTopic)
      .filter((topic) => !topicForms(topic).some((form) => gone.has(form)))
      .flatMap((topic) => safelyExpanded(topic).filter((added) => added !== topic))
  );
  return leaving.filter(
    (topic) =>
      names.has(topic) ||
      (!topicForms(topic).some((form) => isAsked(form)) && !addedByStaying.has(topic))
  );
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
  readonly #blockedAt = new Map<string, number>();
  readonly blockedPullRequestBases = new Set<string>();

  blockRemovedPullRequestBases(named: readonly string[], removed: readonly string[], at = 0): void {
    for (const topic of named.map(normalizeSubscriptionTopic)) {
      if (pullRequestLifecycleBase(topic) !== topic || !removed.includes(topic)) continue;
      this.blockedPullRequestBases.add(topic);
      this.#blockedAt.set(topic, Math.max(at, this.#blockedAt.get(topic) ?? 0));
    }
  }

  expand(named: readonly string[], askedAt?: number): readonly string[] {
    const allowed = new Set(
      named
        .map(normalizeSubscriptionTopic)
        .map((topic) => pullRequestFollowBase(topic) ?? pullRequestLifecycleBase(topic))
    );
    return expandSubscriptionTopics(named).filter(
      (topic) =>
        !this.blockedPullRequestBases.has(topic) ||
        (allowed.has(topic) && this.#isNewAsk(topic, askedAt))
    );
  }

  #isNewAsk(base: string, at: number | undefined): boolean {
    return at !== undefined && at > (this.#blockedAt.get(base) ?? 0);
  }

  constructor(
    topics?: Iterable<string>,
    isAskedElsewhere: (topic: string) => boolean = () => false
  ) {
    super(topics);
    this.#isAskedElsewhere = isAskedElsewhere;
  }

  follow(named: readonly string[], inbox: string, askedAt?: number): AddedFollows {
    const requested = this.expand(named, askedAt);
    const followedBefore = new Set(requested.filter((topic) => topic === inbox || this.has(topic)));
    const fresh = requested.filter((topic) => !followedBefore.has(topic));
    for (const topic of fresh) this.add(topic);
    return { requested, followedBefore, fresh };
  }

  asked(): readonly string[] {
    return [...this.#asked.keys()];
  }

  askedTimes(): readonly (readonly [string, number])[] {
    return [...this.#asked];
  }

  askedAfter(topic: string, at: number | undefined): boolean {
    if (at === undefined) return false;
    const forms = topicForms(topic);
    for (const [named, askedAt] of this.#asked) {
      if (askedAt > at && safelyExpanded(named).some((name) => forms.includes(name))) return true;
    }
    return false;
  }

  ask(named: Iterable<string>, turn = 0, askedAt?: number): boolean {
    let changed = false;
    for (const topic of named) {
      const full = normalizeSubscriptionTopic(topic);
      if (this.has(full)) {
        changed ||= !this.#asked.has(full);
        this.#asked.set(full, Math.max(turn, this.#asked.get(full) ?? 0));
        const base = pullRequestFollowBase(full) ?? pullRequestLifecycleBase(full);
        if (base !== undefined && this.#isNewAsk(base, askedAt)) {
          if (this.blockedPullRequestBases.delete(base)) changed = true;
          this.#blockedAt.delete(base);
        }
      }
    }
    return changed;
  }

  endedBy(named: readonly string[]): readonly string[] {
    return endedTopics(
      named,
      (topic) => this.#asked.has(topic) || this.#isAskedElsewhere(topic),
      this
    );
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
    this.blockedPullRequestBases.clear();
    this.#blockedAt.clear();
    super.clear();
  }
}
