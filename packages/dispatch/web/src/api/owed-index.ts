import type { Query } from "@tanstack/react-query";

const OWED_INDEX_FIRST_WAIT_MS = 2_000;

const OWED_INDEX_LONGEST_WAIT_MS = 60_000;

function rows(value: unknown): readonly unknown[] {
  return Array.isArray(value) ? value : [];
}

/** True of an answer that can lack something because a document's newest text is not indexed yet. */
function owesAnIndex(answer: unknown): boolean {
  if (answer === null || typeof answer !== "object") return false;
  const { description_references, index_owed, items, targets } = answer as Readonly<
    Record<string, unknown>
  >;
  return (
    Boolean(index_owed) ||
    [description_references, items, targets].some((part) => rows(part).some(owesAnIndex))
  );
}

const owedSince = new WeakMap<Query, number>();

/**
 * How long a drawn read waits before it asks again while its answer owes an index. The event that
 * ends the work on an index reaches only a reader who sees every project, so the others have to ask.
 * Each wait is as long as the reader has waited already, failed reads included.
 */
export function owedIndexWait(query: Query): number | false {
  const { data, dataUpdatedAt, errorUpdatedAt } = query.state;
  if (!owesAnIndex(data)) {
    owedSince.delete(query);
    return false;
  }
  const since = owedSince.get(query) ?? dataUpdatedAt;
  owedSince.set(query, since);
  return Math.min(
    Math.max(dataUpdatedAt - since, errorUpdatedAt - since, OWED_INDEX_FIRST_WAIT_MS),
    OWED_INDEX_LONGEST_WAIT_MS
  );
}
