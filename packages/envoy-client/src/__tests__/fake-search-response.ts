import type {
  SearchResponse,
  SearchResult,
  SearchResultsPage,
  SearchResultsPageAbsentAs,
} from "@legion/contracts";
import type { SearchResultsV2 } from "@legion/contracts/dispatch-api-v2";

type SearchResponseOverrides = { readonly took_ms?: number } & (
  | SearchResultsPageAbsentAs<never>
  | SearchResultsPage
);

const PAGING_FIELD_MARKERS: Record<keyof SearchResultsPage, true> = {
  total: true,
  reachable: true,
  limit: true,
  offset: true,
};
const PAGING_FIELDS = Object.keys(PAGING_FIELD_MARKERS) as (keyof SearchResultsPage)[];

export function fakeSearchPage(...asked: Parameters<typeof fakeSearchResponse>) {
  const { results, ...answer } = fakeSearchResponse(...asked);
  return { ...answer, items: results, filters: { project: [] } } satisfies Omit<
    SearchResultsV2,
    "items"
  > & { readonly items: SearchResponse["results"] };
}

export function fakeSearchResponse(
  hits: readonly SearchResult[],
  overrides: SearchResponseOverrides = {}
): SearchResponse {
  const body: Omit<SearchResponse, keyof SearchResultsPage> = {
    results: hits as SearchResult[],
    took_ms: 0,
    filters: {},
    query: { operators: [], broadened: false },
  };
  const merged = {
    ...body,
    total: hits.length,
    reachable: hits.length,
    limit: 20,
    offset: 0,
    ...overrides,
  };
  const undefinedFields = PAGING_FIELDS.filter((field) => merged[field] === undefined);
  if (undefinedFields.length > 0 && undefinedFields.length < PAGING_FIELDS.length) {
    throw new Error(
      `fakeSearchResponse: half-present paging override left ${undefinedFields.join(", ")} ` +
        "undefined while the rest answered numbers; override all four paging fields together or none."
    );
  }
  return merged as SearchResponse;
}
