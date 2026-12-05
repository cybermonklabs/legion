/**
 * How many issues one page of the web app's paged issue reads asks for: the listings a table reads
 * a page at a time (`readsInPages`: the priority page's work and the priorities page's work in
 * flight under no priority, through `advancesIssuePagesQuery` and `useIssuePages`), and the whole
 * listing an issues table action checks itself against (`everyAdvancesIssue`, its `listAll`). 200
 * is the most rows a page of INFRA-7103's lists holds, under the route's own most of 250
 * (`MAX_ISSUE_PAGE_LIMIT`).
 *
 * A module of its own, holding this alone and importing nothing, because of who else reads it,
 * each from the checkout it runs from: `e2e/acceptance/priority-page-lab.sh` sends the in-flight
 * fault list and the table's `listAll` a page of this many rows at a time, as that checkout's web
 * app sends them, and cannot measure a checkout that does not export this name, but where the run
 * names the whole form (`READS_WHOLE=1`), as the check's control at the merge base, whose web app
 * reads both whole, does; `e2e/acceptance/priority-page-production.sh` sends the priority page's
 * first page of work as that checkout's page asks for it, and cannot measure without it.
 */
export const ISSUE_PAGE_ROWS = 200;
