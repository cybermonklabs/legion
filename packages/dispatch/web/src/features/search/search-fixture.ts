import type { SearchResult, SearchResultsV2 } from "@legion/contracts/dispatch-api-v2";
import { displayTree, snippetTree } from "../../__tests__/display-trees";
import { searchResponse } from "../../__tests__/search-fixture";

export function searchAnswer(hits: SearchResult[]): SearchResultsV2 {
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
  return searchResponse(read);
}
