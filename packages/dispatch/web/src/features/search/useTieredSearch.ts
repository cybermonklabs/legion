import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import {
  type QueryKey,
  type UseQueryResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";

import { readerOf, requestQueryRead } from "../../api/read-purpose";
import type { SearchResponse } from "../../api/types";
import type { SearchRequest } from "./search-filters";

/** How long the bar waits after a keystroke before it searches the words alone. Short enough
 *  that the list answers the letter just typed, long enough that a fast typist sends one search
 *  for a word rather than one for each of its letters. */
export const KEYSTROKE_DEBOUNCE_MS = 150;
/** How long the bar waits after the last keystroke before it searches by meaning as well as by
 *  words. It has to be clearly longer than the keystroke's wait, or every burst of typing would
 *  pay for an embedding; and short enough that the re-ranked list still reads as part of typing
 *  rather than as something that happened later. Half a second is both: more than three times
 *  the keystroke's wait, and longer than the gap between the letters of a word typed at any
 *  speed a person types at, so a reader who is still typing never pays for it. */
export const MEANING_PAUSE_MS = 500;

/** The one search the list reads, and where the words in the box stand against it. */
export interface TieredSearch {
  /** The words the answer in hand was asked for: the keystroke tier's query, which the pause's
   *  tier only ever replaces for the same words. The list's hits answer these words. */
  readonly asked: string;
  /** The one answer the list, what it says about itself and the highlight all read. */
  readonly search: UseQueryResult<SearchResponse>;
  /** The key `search` is read under, whose fetch out its Retry joins (`useReadRetry`). */
  readonly searchKey: QueryKey;
  /** The pause tier's refusal for the current query, even when keyword rows are still shown. */
  readonly wholeError: Error | null;
  /** Whether the box has moved on from the words the answer in hand was asked for, so the hits
   *  the list would show are of a query the reader has already typed past. */
  readonly waiting: boolean;
}

/**
 * The bar's search in two tiers, which answer as one. The keystroke's tier asks the route for
 * the keyword leg alone (`keywords_only`), which embeds nothing: an embedding behind each
 * keystroke is a second of waiting on a deployment whose embedder is live, and the words answer
 * in tens of milliseconds. The pause's tier is made once the reader stops typing, and asks for
 * the whole search - meaning as well as words - whose fused order then replaces the list the
 * keystrokes painted. Every keystroke starts both waits again, so a reader still typing pays
 * for no embedding.
 *
 * Each tier is its own answer under its own key. Keeping them apart is what lets the keyword
 * list stay painted while the meaning search is still out, and what keeps an answer the reader
 * has moved on from off the list: it lands under the key it was asked for, which the list no
 * longer reads.
 *
 * Typing opens no scope of a person's read (`read-purpose.ts`), so each wait asks for its own
 * tier's search as it ends, before the update that enables it (`requestQueryRead`): both searches
 * answer the person typing. A wait asks under the key the latest render reads, so a chip changed
 * while it runs is asked for as it stands, without the wait starting over. A search the box comes
 * back to keeps its observer, which can join a background refresh of it already out, so the wait
 * also promotes that refresh; the keystroke's wait promotes no fetch of the pause's tier.
 */
export function useTieredSearch({
  enabled,
  holdWithin,
  minimumLength = 2,
  request,
  words,
}: {
  /** Whether the words in the box are a query at all: too short or too long, and the bar says
   *  so in place of searching. */
  readonly enabled: boolean;
  /** The one stretch of typing the words belong to - a reference picker's trigger - inside
   *  which the keyword answer of an earlier query stands in while this query's is out, where
   *  either query's words begin the other's: the list stays painted between the words of one
   *  trigger, and an answer of another trigger, or of words the reader replaced, is never
   *  drawn as this query's. Undefined holds no answer at all. */
  readonly holdWithin?: string;
  readonly minimumLength?: number;
  /** What narrows every leg of the search, the page's project included. The chips belong to the
   *  request and to the key the answer is kept under: a chip added or dropped is another
   *  search, not another reading of this one. */
  readonly request: SearchRequest;
  /** The words in the box, trimmed, as the search is asked for them. */
  readonly words: string;
}): TieredSearch {
  const queryClient = useQueryClient();
  // The two queries the bar searches, one per tier: `debouncedQuery` is the keystroke's and
  // `restedQuery` the pause's.
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [restedQuery, setRestedQuery] = useState("");
  const ready = enabled && words.length >= minimumLength && words.length <= SEARCH_QUERY_MAX;
  const keywordRequest: SearchRequest = { ...request, keywords_only: true };
  const keywordsKey = ["search", words, keywordRequest];
  const meaningKey = ["search", words, request];
  // The keys this render reads, which each wait asks for as it ends: the request is built anew on
  // each render, so the waits read it here rather than start over for it.
  const tierKeys = useRef({ keywords: keywordsKey, meaning: meaningKey });
  tierKeys.current = { keywords: keywordsKey, meaning: meaningKey };

  useEffect(() => {
    // The words in the box have just changed, so the meaning search the keystroke before it was
    // heading for is withdrawn: the timer below is cleared when it has not fired, and where it
    // had, dropping its query here leaves that search with no reader, which aborts the request
    // through the signal React Query hands the search below.
    setRestedQuery("");
    if (!ready) {
      setDebouncedQuery("");
      return;
    }
    const keystroke = window.setTimeout(() => {
      requestQueryRead(queryClient, tierKeys.current.keywords);
      setDebouncedQuery(words);
    }, KEYSTROKE_DEBOUNCE_MS);
    const pause = window.setTimeout(() => {
      requestQueryRead(queryClient, tierKeys.current.meaning);
      setRestedQuery(words);
    }, MEANING_PAUSE_MS);
    return () => {
      window.clearTimeout(keystroke);
      window.clearTimeout(pause);
    };
  }, [queryClient, ready, words]);

  const asksKeywords = ready && debouncedQuery === words;
  // The words each keyword search was asked for within `holdWithin`: an answer stands in for
  // another query's only when its own was asked in the same stretch of typing. React Query
  // offers the last answer this reader held, whichever query it answered, so the stretch is
  // read here rather than trusted from it.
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
  const keywords = useQuery<SearchResponse>({
    enabled: asksKeywords,
    // A new function on each render: React Query reuses a placeholder it already drew without
    // asking again while the function is the same one, which would carry an answer across a
    // change of stretch.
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
    queryFn: (context) =>
      readerOf(context).search(words, keywordRequest, { signal: context.signal }),
    queryKey: keywordsKey,
  });
  const meaning = useQuery({
    enabled: ready && restedQuery === words,
    queryFn: (context) => readerOf(context).search(words, request, { signal: context.signal }),
    queryKey: meaningKey,
  });
  // The fused order once the pause's search of the query in hand has answered, and the keyword
  // order until then.
  const fused = restedQuery === words && meaning.data !== undefined;
  return {
    asked: debouncedQuery,
    search: fused ? meaning : keywords,
    searchKey: fused ? meaningKey : keywordsKey,
    waiting: enabled && debouncedQuery !== words,
    wholeError: restedQuery === words ? meaning.error : null,
  };
}
