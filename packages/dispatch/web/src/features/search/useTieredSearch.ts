import type { SearchResultsV2 } from "@legion/contracts/dispatch-api-v2";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { type UseQueryResult, useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { ApiError, api } from "../../api/client";
import type { SearchRequest } from "./search-filters";

export const KEYSTROKE_DEBOUNCE_MS = 150;
export const MEANING_PAUSE_MS = 500;

export interface TieredSearch {
  readonly asked: string;
  readonly search: UseQueryResult<SearchResultsV2>;
  readonly wholeError: Error | null;
  readonly pausedAt: number | undefined;
  readonly waiting: boolean;
}

async function searchKeywords(
  words: string,
  request: SearchRequest,
  signal: AbortSignal
): Promise<SearchResultsV2> {
  try {
    return await api.search(words, request, { signal });
  } catch (error) {
    if (
      !(error instanceof ApiError) ||
      error.code !== "QUERY_KEY_UNKNOWN" ||
      error.body.key !== "count"
    ) {
      throw error;
    }
    return await api.search(words, { ...request, count: undefined }, { signal });
  }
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
  const keywordRequest: SearchRequest = { ...request, count: "none", keywords_only: true };
  const keywords = useQuery<SearchResultsV2>({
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
    queryFn: ({ signal }) => searchKeywords(words, keywordRequest, signal),
    queryKey: ["search", words, keywordRequest],
  });
  const meaning = useQuery({
    enabled: ready && restedQuery === words,
    queryFn: ({ signal }) => api.search(words, request, { signal }),
    queryKey: ["search", words, request],
  });
  return {
    asked: debouncedQuery,
    pausedAt: ready && restedQuery === words ? pausedAt.current : undefined,
    search: restedQuery === words && meaning.data !== undefined ? meaning : keywords,
    waiting: enabled && debouncedQuery !== words,
    wholeError: restedQuery === words ? meaning.error : null,
  };
}
