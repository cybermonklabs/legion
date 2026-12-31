import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import {
  hashKey,
  type QueryKey,
  type UseQueryResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import { api } from "../../api/client";
import { projectVisibilityKey } from "../../api/other-reads";
import { useRefusedReads } from "../../api/page-error";
import { watchListItemRecovery } from "../../api/query-client";
import type { SearchResponse, SearchResult } from "../../api/types";
import { readRefusedItem } from "../refs/refused-item-read";
import { nodeRouteFromHref } from "../refs/routes";
import { referenceReadKeys } from "../refs/target-id";
import type { SearchRequest } from "./search-filters";

export const KEYSTROKE_DEBOUNCE_MS = 150;
export const MEANING_PAUSE_MS = 500;
const NO_RESULTS: readonly SearchResult[] = [];

type CachedSearchResponse = SearchResponse & { readonly sourceKey: QueryKey };

function hitReads(hit: SearchResult) {
  const reads = referenceReadKeys(nodeRouteFromHref(hit.href));
  if (hit.owner.kind === "issue") reads.push(["issue", hit.owner.key]);
  if (hit.owner.kind === "document" && hit.owner.artifact_id !== undefined) {
    reads.push(["artifact", hit.owner.artifact_id]);
  }
  if (hit.owner.project !== undefined) reads.push(projectVisibilityKey(hit.owner.project));
  if (hit.kind === "document") reads.push(["artifact", hit.id]);
  if (hit.question_document != null) reads.push(["artifact", hit.question_document]);
  return reads;
}

export interface TieredSearch {
  readonly asked: string;
  readonly search: UseQueryResult<SearchResponse>;
  readonly sourceKey: QueryKey;
  readonly canShow: (hit: SearchResult) => boolean;
  readonly visibleResults: readonly SearchResult[];
  readonly wholeError: Error | null;
  readonly pausedAt: number | undefined;
  readonly waiting: boolean;
}

export function useTieredSearch({
  enabled,
  holdWithin,
  minimumLength = 2,
  request,
  words,
}: {
  readonly enabled: boolean;
  readonly holdWithin?: string;
  readonly minimumLength?: number;
  readonly request: SearchRequest;
  readonly words: string;
}): TieredSearch {
  const client = useQueryClient();
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [restedQuery, setRestedQuery] = useState("");
  const pausedAt = useRef(0);
  const ready = enabled && words.length >= minimumLength && words.length <= SEARCH_QUERY_MAX;

  useEffect(() => {
    setRestedQuery("");
    if (!ready) {
      setDebouncedQuery("");
      return;
    }
    const keystroke = window.setTimeout(() => setDebouncedQuery(words), KEYSTROKE_DEBOUNCE_MS);
    const pause = window.setTimeout(() => {
      pausedAt.current = performance.now();
      setRestedQuery(words);
    }, MEANING_PAUSE_MS);
    return () => {
      window.clearTimeout(keystroke);
      window.clearTimeout(pause);
    };
  }, [ready, words]);

  const asksKeywords = ready && debouncedQuery === words;
  const askedIn = useRef<{ readonly within: string | undefined; readonly words: Set<string> }>({
    within: undefined,
    words: new Set(),
  });
  useEffect(() => {
    if (holdWithin === undefined || !asksKeywords) return;
    if (askedIn.current.within !== holdWithin) {
      askedIn.current = { within: holdWithin, words: new Set() };
    }
    askedIn.current.words.add(words);
  }, [asksKeywords, holdWithin, words]);
  const keywordRequest: SearchRequest = { ...request, keywords_only: true };
  const keywordKey = ["search", words, keywordRequest];
  const meaningKey = ["search", words, request];
  const keywordHash = hashKey(keywordKey);
  const meaningHash = hashKey(meaningKey);
  useLayoutEffect(() => {
    if (!ready) return;
    const recover = (listHash: string) =>
      watchListItemRecovery<CachedSearchResponse>(
        client,
        listHash,
        ({ results }) => (results ?? []).flatMap(hitReads),
        (key) => readRefusedItem(client, key)
      );
    const stopKeywords = recover(keywordHash);
    const stopMeaning = recover(meaningHash);
    return () => {
      stopKeywords();
      stopMeaning();
    };
  }, [client, keywordHash, meaningHash, ready]);
  const keywords = useQuery<CachedSearchResponse>({
    enabled: asksKeywords,
    placeholderData:
      holdWithin === undefined
        ? undefined
        : (previous, previousQuery) => {
            const from = previousQuery?.queryKey[1];
            const held =
              typeof from === "string" &&
              words !== "" &&
              askedIn.current.within === holdWithin &&
              askedIn.current.words.has(from) &&
              (words.startsWith(from) || from.startsWith(words));
            return held ? previous : undefined;
          },
    queryFn: async ({ queryKey, signal }) => ({
      ...(await api.search(words, keywordRequest, { signal })),
      sourceKey: queryKey,
    }),
    queryKey: keywordKey,
  });
  const meaning = useQuery({
    enabled: ready && restedQuery === words,
    queryFn: async ({ queryKey, signal }) => ({
      ...(await api.search(words, request, { signal })),
      sourceKey: queryKey,
    }),
    queryKey: meaningKey,
  });
  const showsMeaning = restedQuery === words && meaning.data !== undefined;
  const search = showsMeaning ? meaning : keywords;
  const results = search.data?.results;
  const refused = useRefusedReads();
  const key = ["search", words, showsMeaning ? request : keywordRequest];
  const sourceKey = search.data?.sourceKey ?? key;
  const searchRefused = refused([key, sourceKey]);
  const visibleResults = useMemo(
    () =>
      searchRefused
        ? NO_RESULTS
        : (results?.filter((result) => !refused(hitReads(result))) ?? NO_RESULTS),
    [refused, results, searchRefused]
  );
  return {
    asked: debouncedQuery,
    canShow: (hit) => !searchRefused && !refused(hitReads(hit)),
    pausedAt: ready && restedQuery === words ? pausedAt.current : undefined,
    search,
    sourceKey,
    visibleResults,
    waiting: enabled && debouncedQuery !== words,
    wholeError: restedQuery === words ? meaning.error : null,
  };
}
