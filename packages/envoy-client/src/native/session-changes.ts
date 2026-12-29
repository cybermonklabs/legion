import { isAnswerBeingSaved, type NewsQueue, type TopicChange } from "./session-news";

export interface PendingChange extends TopicChange {
  readonly until?: number;
  readonly before: readonly Omit<TopicChange, "topic">[];
}

/** The agent's changes that are not settled, beside the news that can settle them. */
export interface ChangeQueue extends NewsQueue {
  readonly changes: ReadonlyMap<string, PendingChange>;
}

export function chain({ before, topic, until, ...word }: PendingChange): PendingChange["before"] {
  return [...before, word];
}

export function joined(
  words: ReadonlyMap<string, PendingChange>,
  newer: readonly TopicChange[]
): Map<string, PendingChange> {
  const changes = new Map(words);
  for (const word of newer) {
    const previous = changes.get(word.topic);
    const older = previous === undefined ? [] : chain(previous);
    if (older.some(({ id }) => id === word.id)) continue;
    changes.delete(word.topic);
    changes.set(word.topic, { ...word, before: older });
  }
  return changes;
}

export function withWhole(
  state: ChangeQueue,
  words: readonly TopicChange[]
): ReadonlyMap<string, PendingChange> {
  const changes = joined(new Map(), words);
  for (const [topic, word] of state.changes) {
    const listed = changes.get(topic);
    if (listed === undefined || listed.id === word.id) changes.set(topic, word);
    else if (isAnswerBeingSaved(state, word.id))
      changes.set(topic, { ...listed, before: [...chain(word), ...listed.before] });
    else changes.set(topic, { ...word, before: [...chain(listed), ...word.before] });
  }
  return changes;
}

export function withoutMarks({ wasFollowed, before, ...word }: PendingChange): PendingChange {
  return { ...word, before: before.map(({ id, kind }) => ({ id, kind })) };
}

export function readyChanges(state: ChangeQueue, now: number): readonly PendingChange[] {
  return [...state.changes.values()].filter(
    (word) => (word.until === undefined || now >= word.until) && !isAnswerBeingSaved(state, word.id)
  );
}
