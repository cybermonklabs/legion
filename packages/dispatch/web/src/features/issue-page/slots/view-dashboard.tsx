import { lazy, type ReactNode, Suspense, useEffect } from "react";
import { pageInkText } from "../../../theme/shell-classes";
import { STAGE_COLUMN } from "../page-structure";
import type { ViewSlotProps } from "./stage";

const DashboardTab = lazy(() => import("../../dashboard/DashboardTab"));

export function ViewDashboardSlot({ issue, onAddressDrawn }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  return (
    <div className={`${STAGE_COLUMN} pb-6 ${pageInkText}`} data-dashboard="">
      <Suspense fallback={null}>
        <DashboardTab issueKey={issue.key} page="new" />
      </Suspense>
    </div>
  );
}
