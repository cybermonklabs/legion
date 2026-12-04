import { lazy, type ReactNode } from "react";

import { IssuePage as TodaysIssuePage } from "../issue/IssuePage";
import { parseIssuePath } from "../refs/page-routes";
import { addressPreset } from "./address-preset";
import { useIssuePageChoice } from "./choice";
import { DashboardTab } from "./dashboard-chunk";

/** Whether the address the browser is at opens the Dashboard view, by the page's own rule
 *  (`addressPreset`, which `issueAddress` reads its preset by), read as the new page reads it:
 *  the route `parseIssuePath` gives the path and the search (`IssueOutlinePage.tsx`), under the
 *  router that follows the browser's address (`main.tsx`). */
function opensDashboard(): boolean {
  const { hash, pathname, search } = window.location;
  const route = parseIssuePath(pathname, search);
  return route !== undefined && addressPreset(route, search, hash) === "dashboard";
}

/**
 * The new page, whose chunk `lazy` asks for as it first renders. Where the address it renders at
 * opens the Dashboard view, the new page's opening view, the loader starts Dashboard's chunk beside
 * the page's own and answers once both have arrived: the view then draws Dashboard in the commit
 * that draws the outline's slots (`heldLazy`), and Dashboard's reads go out beside the outline's,
 * its names read among them. A Dashboard chunk that arrives late delays that commit and adds no
 * wave of reads (R9 of dispatch://INFRA-6276/spec). A Dashboard chunk that fails is swallowed
 * here: the view asks for it again as it mounts, where a failure reaches its error boundary. An
 * address that opens another view starts no Dashboard load, so its chunk is fetched only when the
 * reader opens it (dispatch://INFRA-5702 R14).
 */
const IssueOutlinePage = lazy(() =>
  Promise.all([
    import("./IssueOutlinePage"),
    opensDashboard() ? DashboardTab.load().catch(() => undefined) : undefined,
  ]).then(([module]) => ({ default: module.IssueOutlinePage }))
);

/**
 * The page an issue's address draws: the new page for a reader who chose it, else today's.
 *
 * `app.tsx` loads this file with `lazy`, and the build names a lazy chunk after the module that
 * `import()` names, so this file is `IssuePage.tsx` and exports `IssuePage`: the chunk keeps the
 * name `IssuePage-<hash>.js`, and the browser rows that abort or hold `/assets/IssuePage-*.js`
 * keep their meaning. Today's page is imported statically, so that chunk holds it as it does
 * now; the new page is loaded with `lazy`, so a reader with the setting off downloads none of its
 * chunk - only the rule its loader reads the address by (`address-preset.ts`) and Dashboard's
 * loader (`dashboard-chunk.ts`) - and the app's `Suspense` shows today's skeleton while its chunk
 * loads.
 */
export function IssuePage(): ReactNode {
  return useIssuePageChoice()[0] === "outline" ? <IssueOutlinePage /> : <TodaysIssuePage />;
}
