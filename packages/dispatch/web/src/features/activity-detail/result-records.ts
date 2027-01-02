import type { IssueReadV2 } from "@legion/contracts/dispatch-api-v2";
import {
  type QueryClient,
  type UseQueryResult,
  useQueries,
  useQueryClient,
} from "@tanstack/react-query";
import type { DispatchEvent } from "../../api/types";
import { accessRefusal, issueAtQuery, issueRecordQuery, readableData } from "./detail-read";

const MOST_ANCESTORS = 20;

type EventsRead = UseQueryResult<readonly DispatchEvent[]>;

export interface EventReads {
  readonly events: readonly DispatchEvent[];
  readonly failed: EventsRead | null;
  readonly pending: boolean;
  readonly refused: ReadonlySet<string>;
  readonly unread: boolean;
}

function lost(read: {
  readonly data: unknown;
  readonly error: unknown;
  readonly isPending: boolean;
}) {
  return !read.isPending && readableData(read) === undefined;
}

export function eventReads(keys: readonly string[]) {
  return (reads: readonly EventsRead[]): EventReads => ({
    events: reads.flatMap((read) => readableData(read) ?? []),
    failed: reads.find((read) => read.isError && !accessRefusal(read.error)) ?? null,
    pending: reads.some((read) => read.isPending),
    refused: new Set(keys.filter((_, index) => accessRefusal(reads[index]?.error))),
    unread: reads.some(lost),
  });
}

function ancestorsOf(
  client: QueryClient,
  keys: readonly string[],
  moment: string | null
): { readonly ancestors: readonly string[]; readonly cut: boolean } {
  const seen = new Set(keys);
  const ancestors: string[] = [];
  const frontier = [...keys];
  for (let next = frontier.shift(); next !== undefined; next = frontier.shift()) {
    const state = client.getQueryState<IssueReadV2>(issueAtQuery(next, moment).queryKey);
    const parent = state === undefined ? null : (readableData(state)?.parent ?? null);
    if (parent === null || seen.has(parent)) continue;
    if (ancestors.length === MOST_ANCESTORS) return { ancestors, cut: true };
    seen.add(parent);
    ancestors.push(parent);
    frontier.push(parent);
  }
  return { ancestors, cut: false };
}

export function useAncestorRecords(keys: readonly string[], moment: string | null): EventReads {
  const client = useQueryClient();
  const { ancestors, cut } = ancestorsOf(client, keys, moment);
  const walking = useQueries({
    combine: (reads) => ({
      lost: reads.some(lost),
      pending: reads.some((read) => read.isPending),
    }),
    queries: [...keys, ...ancestors].map((key) => issueAtQuery(key, moment)),
  });
  const records = useQueries({
    combine: eventReads(ancestors),
    queries: ancestors.map((key) => issueRecordQuery(key, moment)),
  });
  return {
    ...records,
    pending: walking.pending || records.pending,
    unread: cut || walking.lost || records.unread,
  };
}
