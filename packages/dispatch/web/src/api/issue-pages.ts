/**
 * How many issues the first page of the web app's paged issue reads asks for: the listings a
 * table reads in pages (`readsInPages`: the priority page's work and the priorities page's work
 * in flight under no priority, through `listingFirstPageQuery`), which draw that page while their
 * one whole read is out. It asks for no more rows than the route answers a page with
 * (`MAX_ISSUE_PAGE_LIMIT`).
 *
 * `advancesIssuePage` in `queries.ts` asks for this many rows as its page's `limit`. The production
 * probe, `packages/envoy/scripts/dispatch-acceptance/priority-page-production.sh`, reads the page's
 * first-page request from a fixture of its own, which `issue-pages.test.ts` holds equal to this
 * count and to the request `advancesIssuePage` sends.
 */
export const ISSUE_PAGE_ROWS = 200;
