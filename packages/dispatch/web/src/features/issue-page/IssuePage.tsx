import { lazy, type ReactNode } from "react";

import { IssuePage as TodaysIssuePage } from "../issue/IssuePage";
import { useIssuePageChoice } from "./choice";

/**
 * The new page's chunk, with Dashboard's asked for beside it: Dashboard is the view the new page
 * opens on (`issue-address.ts`), so the page draws once both have come down, and the view draws
 * Dashboard from the code it is handed (`holdDashboard`) in the commit that draws the page. Its
 * reads then go out with the outline's first reads, never once one of those has answered, which
 * would be a third wave of the outline reader's page (`e2e/landing-reads.e2e.ts`). Dashboard's
 * chunk failing to load holds the page back no longer than it takes to fail: the view's own
 * `lazy` import asks for it again when it draws (`slots/view-dashboard.tsx`).
 */
const IssueOutlinePage = lazy(() =>
  Promise.all([
    import("./IssueOutlinePage"),
    import("../dashboard/DashboardTab").catch(() => undefined),
  ]).then(([outline, dashboard]) => {
    if (dashboard !== undefined) outline.holdDashboard(dashboard.default);
    return { default: outline.IssueOutlinePage };
  })
);

/**
 * The page an issue's address draws: the new page for a reader who chose it, else today's.
 *
 * `app.tsx` loads this file with `lazy`, and the build names a lazy chunk after the module that
 * `import()` names, so this file is `IssuePage.tsx` and exports `IssuePage`: the chunk keeps the
 * name `IssuePage-<hash>.js`, and the browser rows that abort or hold `/assets/IssuePage-*.js`
 * keep their meaning. Today's page is imported statically, so that chunk holds it as it does
 * now; the new page is loaded with `lazy`, so a reader with the setting off downloads nothing of
 * it, nor of Dashboard until they open its tab, and the app's `Suspense` shows today's skeleton
 * while its chunk loads.
 */
export function IssuePage(): ReactNode {
  return useIssuePageChoice()[0] === "outline" ? <IssueOutlinePage /> : <TodaysIssuePage />;
}
