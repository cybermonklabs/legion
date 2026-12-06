/**
 * How many issues the first page of the web app's paged issue reads asks for: the listings a
 * table reads in pages (`readsInPages`: the priority page's work and the priorities page's work
 * in flight under no priority, through `listingFirstPageQuery`), which draw that page while their
 * one whole read is out. It asks for no more rows than the route answers a page with
 * (`MAX_ISSUE_PAGE_LIMIT`).
 *
 * A module of its own, holding this alone and importing nothing, because the lab's check reads it
 * from the checkout it runs from: `packages/dispatch/e2e/acceptance/priority-page-lab.sh` sends
 * the in-flight fault list as the web app reads it, a first page of this many rows beside its
 * whole read. It cannot measure a checkout that does not export this name, but where the run
 * names the whole form (`READS_WHOLE=1`), as the check's control at the merge base, whose web app
 * reads the list whole, does. The production probe beside it, `priority-page-production.sh`,
 * reads the page's first-page request from a fixture of its own, which `issue-pages.test.ts` holds
 * equal to this count and to the request `advancesIssuePage` sends.
 */
export const ISSUE_PAGE_ROWS = 200;
