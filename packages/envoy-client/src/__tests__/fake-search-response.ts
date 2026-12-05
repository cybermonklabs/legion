import type {
  SearchResponse,
  SearchResult,
  SearchResultsPage,
  SearchResultsPageAbsentAs,
} from "@legion/contracts";

/** `fakeSearchResponse`'s paging override: all four of `SearchResultsPage`'s fields together, or
 * none of them (the same all-or-nothing shape `SearchResponse` itself enforces), never a subset —
 * `{ limit: 5 }` alone fails to compile. It does not forbid one field explicitly `undefined`
 * while the rest are numbers (`{ total: undefined, reachable: 5, limit: 5, offset: 0 }` still
 * compiles): without project-wide `exactOptionalPropertyTypes`, TypeScript always widens an
 * optional property to admit an explicit `undefined` regardless of its declared type, so `never`
 * closes out a concrete value but not that one. `fakeSearchResponse` below catches that residual
 * gap at runtime instead. `total_capped` rides beside them: false, an exact count, unless a test
 * about a capped count names it. */
type SearchResponseOverrides = { readonly took_ms?: number; readonly total_capped?: boolean } & (
  | SearchResultsPageAbsentAs<never>
  | SearchResultsPage
);

// Every key of SearchResultsPage, named once: a field added to or renamed on SearchResultsPage
// leaves this object literal missing (or holding an unknown) key and fails to compile until it's
// listed here too, same as SearchResultsPageAbsentAs<V> and SearchResponseOverrides above.
const PAGING_FIELD_MARKERS: Record<keyof SearchResultsPage, true> = {
  total: true,
  reachable: true,
  limit: true,
  offset: true,
};
const PAGING_FIELDS = Object.keys(PAGING_FIELD_MARKERS) as (keyof SearchResultsPage)[];

/** A `dispatch_search` response body for one page of `hits`: paging fields default to a single
 * complete page (`total`/`reachable` equal to the hit count, `limit` 20, `offset` 0), overridable
 * for a test that exercises paging. Throws if an override leaves the merged response half-present
 * (some of `total`/`reachable`/`limit`/`offset` numbers, the rest explicitly `undefined`) — the
 * one invalid shape `SearchResponseOverrides`'s type can't reject on its own. */
export function fakeSearchResponse(
  hits: readonly SearchResult[],
  overrides: SearchResponseOverrides = {}
): SearchResponse {
  // Everything `SearchResponse` requires apart from paging, typed rather than cast: a field the
  // response grows (as `filters` and `query` were grown here) is missing from this binding and
  // fails to compile with TS2741, instead of slipping silently through the cast below.
  const body: Omit<SearchResponse, keyof SearchResultsPage> = {
    results: hits as SearchResult[],
    took_ms: 0,
    // What the route answers for a plain query: no chip narrowed it and no operator form was
    // written in it. The two fields are required of a SearchResponse, so a fake that left them
    // out would be a shape Dispatch never answers.
    filters: {},
    query: { operators: [], broadened: false },
    // A count under the cap: Dispatch counted every match, as a page of the hits in hand says.
    total_capped: false,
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
  // The cast covers the four paging fields alone: an override may answer each of them an explicit
  // `undefined` (the legacy pre-paging shape the guard above lets through whole), which
  // `SearchResponse`'s four required numbers refuse. Every other field `SearchResponse` requires
  // is `body`'s to check, and `body` refuses one that is missing rather than hiding it here.
  return merged as SearchResponse;
}

/** The owner both rows of `placedIssueHits` belong to: the issue itself. */
const placedIssueOwner = {
  key: "LEGION-4",
  kind: "issue",
  status: "todo",
  title: "Harbour crane maintenance",
} as const;

/** An issue hit that Dispatch's placement stood directly above one of the issue's own documents
 * (Go's `searchPlacement`, RB5 of dispatch://INFRA-5537/spec), then that document's own hit, as a
 * search of the present answers them. The issue's row keeps the shape of every issue hit - kind
 * `issue`, the issue's own `href`, no `block_id` and no `artifact` - and carries the document's
 * rank; its snippet is the passage the document matched. */
export const placedIssueHits: readonly SearchResult[] = [
  {
    href: "/issues/LEGION-4",
    id: "LEGION-4",
    issue: { key: "LEGION-4", status: "todo", title: "Harbour crane maintenance" },
    kind: "issue",
    owner: placedIssueOwner,
    rank: 1 / 61,
    snippet: "Grease the <mark>capstan</mark> before the season.",
  },
  {
    artifact: { name: "plan.md", slug: "plan" },
    href: "/issues/LEGION-4/artifacts/plan?q=capstan",
    id: "document-4",
    issue: { key: "LEGION-4", status: "todo", title: "Harbour crane maintenance" },
    kind: "document",
    owner: placedIssueOwner,
    rank: 1 / 61,
    snippet: "Grease the <mark>capstan</mark> before the season.",
  },
];
