import { heldLazy } from "../../lib/held-lazy";

/**
 * Dashboard's code for the new page, in the chunk of its own that today's page loads it from too
 * (`issue/IssuePage.tsx`): the build names a lazy chunk after the module `import()` names, so both
 * pages load the one chunk `DashboardTab-<hash>.js`. This module holds that `import()` and no file
 * of the chunk, so the issue page's chunk, which holds today's page and this module, holds none of
 * Dashboard's files (dispatch://INFRA-5702 R14).
 *
 * The chunk is fetched only when the reader opens Dashboard. Where the new page first draws at an
 * address that draws the Dashboard view (`drawsDashboard`), it comes down beside the outline's own
 * chunk, and the outline waits for both (`IssuePage.tsx`); the view then draws Dashboard in the
 * commit that draws the outline's slots (`heldLazy`). Every other opening of Dashboard - from
 * another view, or at an address the reader goes to after the first - asks for the chunk as the
 * view mounts, where no earlier opening has fetched it (`slots/view-dashboard.tsx`).
 */
export const DashboardTab = heldLazy(() => import("../dashboard/DashboardTab"));
