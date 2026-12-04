import { lazy, type ReactNode } from "react";

import { IssuePage as TodaysIssuePage } from "../issue/IssuePage";
import { parseIssuePath } from "../refs/page-routes";
import { drawsDashboard } from "./address-preset";
import { useIssuePageChoice } from "./choice";
import { loadDashboard } from "./dashboard-chunk";

/** Whether the address the browser is at draws the Dashboard view, by the page's own rule
 *  (`drawsDashboard`, which reads the view by the rule `issueAddress` reads its preset by), read
 *  as the new page reads it: the route `parseIssuePath` gives the path and the search
 *  (`IssueOutlinePage.tsx`), under the router that follows the browser's address (`main.tsx`). */
function addressDrawsDashboard(): boolean {
  const { hash, pathname, search } = window.location;
  const route = parseIssuePath(pathname, search);
  return route !== undefined && drawsDashboard(route, search, hash);
}

/**
 * The new page, whose chunk `lazy` asks for as it first renders. Where the address it first
 * renders at draws the Dashboard view - opens it, the new page's opening view, and names no node
 * beside it - this `lazy` also calls Dashboard's loader (`loadDashboard`), so Dashboard's chunk
 * comes down beside the page's own, and answers once both have arrived: the module is there when
 * the view first mounts, so the view's `lazy` waits on no fetch, and Dashboard's reads go out in
 * the same wave as the outline's reads, its names read among them. A Dashboard chunk that arrives
 * late delays the outline's first draw and adds no wave of reads (R9 of
 * dispatch://INFRA-6276/spec). An address that opens Dashboard and names a node
 * (`/dashboard?comment=<id>`) draws the outline in the view's place (`slots/stage.tsx`), so the
 * outline waits for no Dashboard chunk there, and Dashboard does not mount there only to send its
 * reads and unmount. A Dashboard chunk that fails here is left to the view: it asks for the same
 * import again as it mounts, and a failure there reaches the page's error boundary (`ErrorBoundary`
 * in `app.tsx`) and is what `DeploymentResilience` already decides about (`vite:preloadError`).
 * An address that draws another view starts no Dashboard load here, and this `lazy` runs once, at
 * the address the page first renders at: anywhere else the chunk is fetched only when the reader
 * opens Dashboard, as the view mounts (dispatch://INFRA-5702 R14).
 */
const IssueOutlinePage = lazy(() =>
  Promise.all([
    import("./IssueOutlinePage"),
    addressDrawsDashboard() ? loadDashboard().catch(() => undefined) : undefined,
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
