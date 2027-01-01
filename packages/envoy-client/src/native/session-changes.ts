import {
  isAnswerBeingSaved,
  isOfKnownTopic,
  isRemovalBeingSaved,
  type NewsQueue,
  type TopicChange,
  wordsAfter,
} from "./session-news";

export interface PendingChange extends TopicChange {
  readonly until?: number;
  readonly before: readonly Omit<TopicChange, "topic">[];
}

interface ChangeQueue extends NewsQueue {
  readonly changes: ReadonlyMap<string, PendingChange>;
}

export interface NamedChanges {
  readonly changes: ReadonlyMap<string, PendingChange>;
  readonly named: ReadonlyMap<string, string>;
  readonly leftOut: ReadonlyMap<string, PendingChange["before"]>;
}

export function chain({ before, topic, until, ...word }: PendingChange): PendingChange["before"] {
  return [...before, word];
}

/** @internal The newest follow of a topic with the words before it. An end that came after it is a word of its own. */
export function upToFollow(word: PendingChange): readonly PendingChange[] {
  const words = chain(word);
  const at = words.map(({ kind }) => kind).lastIndexOf("follow");
  const follow = words[at];
  return follow === undefined ? [] : [{ ...follow, topic: word.topic, before: words.slice(0, at) }];
}

export const waitOf = (
  { kind }: Pick<TopicChange, "kind">,
  previous: PendingChange | undefined
): Pick<PendingChange, "until"> =>
  kind === "unfollow" || previous?.until === undefined ? {} : { until: previous.until };

export const isPartOf = (word: PendingChange | undefined, id: string): boolean =>
  word !== undefined && chain(word).some((one) => one.id === id);

export function joined(
  words: ReadonlyMap<string, PendingChange>,
  newer: readonly TopicChange[],
  leftOut: NamedChanges["leftOut"]
): Map<string, PendingChange> {
  const changes = new Map(words);
  for (const word of newer) {
    const previous = changes.get(word.topic);
    const left = (leftOut.get(word.topic) ?? []).filter(({ id }) => id !== word.id);
    const before = previous === undefined ? left : chain(previous);
    if (before.some(({ id }) => id === word.id)) continue;
    changes.delete(word.topic);
    changes.set(word.topic, { ...word, ...waitOf(word, previous), before });
  }
  return changes;
}

export function withWhole(
  state: ChangeQueue & NamedChanges,
  words: readonly TopicChange[]
): NamedChanges {
  const changes = joined(new Map(), words, state.leftOut);
  const leftOut = new Map([...state.leftOut].filter(([topic]) => !changes.has(topic)));
  for (const [topic, word] of state.changes) {
    const listed = changes.get(topic);
    if (listed === undefined && state.named.get(topic) === word.id) leftOut.set(topic, chain(word));
    else if (listed === undefined || listed.id === word.id) changes.set(topic, word);
    else if (isAnswerBeingSaved(state, word.id))
      changes.set(topic, {
        ...listed,
        ...waitOf(listed, word),
      });
    else changes.set(topic, { ...word, before: [...chain(listed), ...word.before] });
  }
  const named = new Map<string, string>();
  for (const { topic } of words) {
    const word = changes.get(topic);
    if (word?.kind === "follow") named.set(topic, word.id);
  }
  return { changes, named, leftOut };
}

export function wordsOnceSaved(
  { changes, news }: ChangeQueue,
  topic: string
): PendingChange["before"] {
  const word = changes.get(topic);
  return word === undefined
    ? []
    : news.reduce((words, entry) => wordsAfter(words, topic, entry.news), chain(word));
}

export const isHeldByRemoval = (state: NewsQueue, { kind, topic }: PendingChange): boolean =>
  kind === "follow" && isRemovalBeingSaved(state, topic);

export function readyChanges(state: ChangeQueue, now: number): readonly PendingChange[] {
  return [...state.changes.values()].filter(
    (word) =>
      (word.until === undefined || now >= word.until) &&
      !isAnswerBeingSaved(state, word.id) &&
      !isHeldByRemoval(state, word)
  );
}

export const ownFollow = (list: string, topic: string): TopicChange => ({
  id: `${list}/${topic}`,
  topic,
  kind: "follow",
});

const isOwnFollow = ({ id, kind }: Omit<TopicChange, "topic">, topic: string): boolean =>
  kind === "follow" && id.endsWith(`/${topic}`);

export const followsOfKnownTopics = (state: ChangeQueue): readonly PendingChange[] =>
  readyChanges(state, Infinity).filter(({ topic }) => {
    const words = wordsOnceSaved(state, topic);
    const newest = words.slice(words.map(({ kind }) => kind).lastIndexOf("unfollow") + 1);
    return newest.some((word) => isOfKnownTopic(word) || isOwnFollow(word, topic));
  });
