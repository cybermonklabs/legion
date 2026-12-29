import type { SearchResponse } from "./dispatch-api.generated";
import type { SEARCH_RESULT_KINDS } from "./dispatch-api-constants";

export type SearchResultKind = (typeof SEARCH_RESULT_KINDS)[number];

export type SearchResultsPage = Readonly<
  Pick<SearchResponse, "total" | "reachable" | "limit" | "offset">
>;

export type SearchResultsPageAbsentAs<V> = { readonly [K in keyof SearchResultsPage]?: V };
