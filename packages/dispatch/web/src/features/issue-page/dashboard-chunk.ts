import { heldLazy } from "../../lib/held-lazy";

/**
 * Dashboard's code for the new page, in the chunk of its own that today's page loads it from too
 * (`issue/IssuePage.tsx`): the build names a lazy chunk after the module `import()` names, so both
 * pages load the one chunk `DashboardTab-<hash>.js`. This module holds that `import()` and no file
 * of the chunk, so the issue page's chunk, which holds today's page and this module, holds none of
 * Dashboard's files (dispatch://INFRA-5702 R14).
 *
 * The chunk is fetched only when the reader opens Dashboard. Where the address the new page lands
 * on opens the Dashboard view, it comes down beside the outline's own chunk, and the outline waits
 * for both (`IssuePage.tsx`); the view then draws Dashboard in the commit that draws the outline's
 * slots (`heldLazy`). Where the reader opens Dashboard from another view, the view asks for the
 * chunk as it mounts (`slots/view-dashboard.tsx`).
 */
export const DashboardTab = heldLazy(() => import("../dashboard/DashboardTab"));
