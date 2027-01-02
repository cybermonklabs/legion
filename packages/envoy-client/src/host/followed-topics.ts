import { normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import { pullRequestLifecycleBase } from "../pull-request-view";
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
  followed: Iterable<string> = [],
  dispatch = false
): readonly string[] {
  const names = new Set(named.map(normalizeSubscriptionTopic).flatMap(topicForms));
  if (dispatch) {
    for (const topic of names) {
      const base = pullRequestLifecycleBase(topic);
      if (base !== undefined && !topicForms(base).some(isAsked)) names.add(base);
    }
  }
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
  readonly blockedPullRequestBases = new Set<string>();

  blockRemovedPullRequestBases(named: readonly string[], removed: readonly string[]): void {
    for (const topic of named) {
      const base = pullRequestLifecycleBase(topic);
      if (base !== undefined && removed.includes(base)) this.blockedPullRequestBases.add(base);
    }
  }

  expand(named: readonly string[]): readonly string[] {
    const explicit = new Set(named.map(pullRequestLifecycleBase));
    return expandSubscriptionTopics(named).filter((topic) => {
      const base = pullRequestLifecycleBase(topic);
      return base === undefined || !this.blockedPullRequestBases.has(base) || explicit.has(base);
    });
  }

  constructor(
    topics?: Iterable<string>,
    isAskedElsewhere: (topic: string) => boolean = () => false
  ) {
    super(topics);
    this.#isAskedElsewhere = isAskedElsewhere;
  }

  follow(named: readonly string[], inbox: string): AddedFollows {
    const requested = this.expand(named);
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

  ask(named: Iterable<string>, turn = 0): boolean {
    const before = this.#asked.size;
    for (const topic of named) {
      const full = normalizeSubscriptionTopic(topic);
      if (this.has(full)) {
        this.#asked.set(full, Math.max(turn, this.#asked.get(full) ?? 0));
        const base = pullRequestLifecycleBase(full);
        if (base !== undefined) this.blockedPullRequestBases.delete(base);
      }
    }
    return this.#asked.size > before;
  }

  endedBy(named: readonly string[], dispatch = false): readonly string[] {
    return endedTopics(
      named,
      (topic) => this.#asked.has(topic) || this.#isAskedElsewhere(topic),
      this,
      dispatch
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
    super.clear();
  }
}
