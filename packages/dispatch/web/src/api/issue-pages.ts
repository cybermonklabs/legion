/**
 * How many issues one page of the web app's paged issue reads asks for: the listings a table reads
 * a page at a time (`readsInPages`: the priority page's work and the priorities page's work in
 * flight under no priority, through `advancesIssuePagesQuery` and `useIssuePages`), and the whole
 * listing an issues table action checks itself against (`everyAdvancesIssue`, its `listAll`). 200
 * is the most rows a page of INFRA-7103's lists holds, under the route's own most of 250
 * (`MAX_ISSUE_PAGE_LIMIT`).
 *
 * A module of its own, holding this alone and importing nothing, because of who else reads it:
 * `e2e/acceptance/priority-page-lab.sh` reads it from the checkout it measures, and sends the
 * in-flight fault list and the table's `listAll` as that checkout's web app sends them. A checkout
 * without it reads both whole, so a run there sends them whole.
 */
export const ISSUE_PAGE_ROWS = 200;
