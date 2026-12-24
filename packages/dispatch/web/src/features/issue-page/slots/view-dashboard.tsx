import { lazy, type ReactNode, Suspense, useEffect } from "react";

import { pageInkText } from "../../../theme/shell-classes";
import type { ViewSlotProps } from "./stage";

const DashboardTab = lazy(() => import("../../dashboard/DashboardTab"));

export function ViewDashboardSlot({ issue, onAddressDrawn }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  return (
    <div className={`mx-auto w-full max-w-[1000px] min-w-0 pb-6 ${pageInkText}`} data-dashboard="">
      <Suspense fallback={null}>
        <DashboardTab issueKey={issue.key} page="new" />
      </Suspense>
    </div>
  );
}
