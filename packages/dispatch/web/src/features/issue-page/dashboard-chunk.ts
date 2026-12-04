import { lazy } from "react";

/**
 * Fetches Dashboard's code for the new page, in the chunk of its own that today's page loads it
 * from too (`issue/IssuePage.tsx`): the build names a lazy chunk after the module `import()`
 * names, so both pages load the one chunk `DashboardTab-<hash>.js`. This module holds that
 * `import()` and no file of the chunk, so the issue page's chunk, which holds today's page and
 * this module, holds none of Dashboard's files (dispatch://INFRA-5702 R14). It is the new page's
 * one loader of that chunk: the view's `DashboardTab` below and the new page's own loader
 * (`IssuePage.tsx`) both call it, so the two cannot fetch different chunks.
 */
export const loadDashboard = () => import("../dashboard/DashboardTab");

/**
 * Dashboard as the view draws it (`slots/view-dashboard.tsx`), its chunk fetched only when the
 * reader opens Dashboard. Where the new page first draws at an address that draws the Dashboard
 * view (`drawsDashboard`), its loader starts the chunk beside the outline's own, and the outline
 * waits for both (`IssuePage.tsx`): the module has arrived when the view first mounts, so `lazy`
 * waits on no fetch, and Dashboard's reads go out in the same wave as the outline's. Every other
 * opening of Dashboard - from another view, or at an address the reader goes to after the first -
 * asks for the chunk as the view mounts, where no earlier opening has fetched it.
 */
export const DashboardTab = lazy(loadDashboard);
