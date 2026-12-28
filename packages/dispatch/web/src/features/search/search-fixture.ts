import { displayTree, snippetTree } from "../../__tests__/display-trees";
import type { SearchResponse, SearchResult, SearchResultsPage } from "../../api/types";

export function searchAnswer(hits: SearchResult[]): SearchResponse & SearchResultsPage {
  const read = hits.map((hit) => ({
    ...hit,
    ...(hit.ask?.state === "answered" &&
    hit.ask.answer !== undefined &&
    hit.ask.answer.text !== null
      ? {
          ask: {
            ...hit.ask,
            answer: { ...hit.ask.answer, text_tree: displayTree(hit.ask.answer.text) },
          },
        }
      : {}),
    snippet_tree: hit.snippet_tree ?? snippetTree(hit.snippet),
  }));
  return {
    filters: {},
    limit: 20,
    offset: 0,
    query: { broadened: false, operators: [] },
    reachable: hits.length,
    results: read,
    took_ms: 1,
    total: hits.length,
  };
}
