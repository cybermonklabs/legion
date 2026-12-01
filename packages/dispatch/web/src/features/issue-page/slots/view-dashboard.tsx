import { lazy, type ReactNode, Suspense, useEffect } from "react";

import { pageInkText } from "../../../theme/shell-classes";
import type HeldDashboardTab from "../../dashboard/DashboardTab";
import type { ViewSlotProps } from "./stage";

/** Dashboard's code, in the chunk of its own that today's page loads it from too
 *  (`issue/IssuePage.tsx`), fetched only when the reader opens it (R14). */
const DashboardTab = lazy(() => import("../../dashboard/DashboardTab"));

/** Dashboard's code where the new page's chunk was loaded with it (`issue-page/IssuePage.tsx`),
 *  and undefined where it was not. */
let heldDashboard: typeof HeldDashboardTab | undefined;

/** Hands the view Dashboard's code, loaded beside the new page's own chunk before the page first
 *  draws (`issue-page/IssuePage.tsx`). The view draws Dashboard from it in the commit that draws
 *  the page, where the `lazy` import would suspend the view and draw Dashboard only in a later
 *  commit, so its reads would go out after the page's first reads rather than beside them. */
export function holdDashboard(tab: typeof HeldDashboardTab): void {
  heldDashboard = tab;
}

/**
 * The Dashboard view (dispatch://INFRA-5702/spec#b-r-new-page): the issue's Dashboard drawn in the
 * outline's place, the new page's opening view. It draws no outline, none of the issue's three
 * sentences, no children's section and no version control: only Dashboard, in the outline's
 * measure.
 *
 * Dashboard draws no node of the issue's tree, so an address that names one beside Dashboard's own
 * (`/dashboard?comment=<id>`) is the outline's to land on: the view tells the stage at once that
 * it draws none (`ViewSlotProps.onAddressDrawn`), and the stage draws the outline in its place.
 */
export function ViewDashboardSlot({ issue, onAddressDrawn }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  const Tab = heldDashboard ?? DashboardTab;
  // `data-dashboard` is the view's own mark, which the browser rows find it by, and under which
  // the words Dashboard draws take the page's link colour (`styles.css`). The view is in the
  // page's ink, as everything Dashboard draws inside it is (dispatch://INFRA-3940 R13).
  return (
    <div className={`mx-auto w-full max-w-[1000px] min-w-0 pb-6 ${pageInkText}`} data-dashboard="">
      <Suspense fallback={null}>
        <Tab issueKey={issue.key} page="new" />
      </Suspense>
    </div>
  );
}
