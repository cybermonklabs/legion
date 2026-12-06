/**
 * How many issues the first page of the web app's paged issue reads asks for: the listings a
 * table reads in pages (`readsInPages`: the priority page's work and the priorities page's work
 * in flight under no priority, through `listingFirstPageQuery`), which draw that page while their
 * one whole read is out. 200 is the most rows a page of the paged lists holds, under this route's
 * own most of 250 (`MAX_ISSUE_PAGE_LIMIT`).
 *
 * A module of its own, holding this alone and importing nothing, because of who else reads it,
 * each from the checkout it runs from: `e2e/acceptance/priority-page-lab.sh` sends the in-flight
 * fault list as the web app reads it, a first page of this many rows beside its whole read. It
 * cannot measure a checkout that does not export this name, but where the run names the whole
 * form (`READS_WHOLE=1`), as the check's control at the merge base, whose web app reads the list
 * whole, does; `e2e/acceptance/priority-page-production.sh` sends the priority page's first page
 * of work as that checkout's page asks for it, and cannot measure without it.
 */
export const ISSUE_PAGE_ROWS = 200;
