import type { Follows } from "./follows";
import { isAnswerBeingSaved, type TopicChange } from "./session-news";

export interface PendingChange extends TopicChange {
  readonly until?: number;
  readonly before: readonly { readonly id: string; readonly kind: TopicChange["kind"] }[];
}

export function chain({ before, id, kind }: PendingChange): PendingChange["before"] {
  return [...before, { id, kind }];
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
  state: Follows,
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

export function readyChanges(state: Follows, now: number): readonly PendingChange[] {
  return [...state.changes.values()].filter(
    (word) => (word.until === undefined || now >= word.until) && !isAnswerBeingSaved(state, word.id)
  );
}
