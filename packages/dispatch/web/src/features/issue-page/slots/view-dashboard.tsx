import { lazy, type ReactNode, Suspense, useEffect } from "react";
import { pageInkText } from "../../../theme/shell-classes";
import { VIEW_COLUMNS } from "../view-columns";
import type { ViewSlotProps } from "./stage";

const DashboardTab = lazy(() => import("../../dashboard/DashboardTab"));

export function ViewDashboardSlot({ issue, onAddressDrawn }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  return (
    <div className={`${VIEW_COLUMNS.dashboard} pb-6 ${pageInkText}`} data-dashboard="">
      <Suspense fallback={null}>
        <DashboardTab issueKey={issue.key} page="new" />
      </Suspense>
    </div>
  );
}
