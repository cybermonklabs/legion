import { type ReactNode, Suspense, useEffect } from "react";

import { LazyThreadsView } from "../../threads/lazy-view";
import type { ViewSlotProps } from "./stage";

export function ViewThreadsSlot({ acts, issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  return (
    <Suspense fallback={null}>
      <LazyThreadsView
        {...(acts === undefined ? {} : { addressActs: acts })}
        issue={issue}
        route={route}
      />
    </Suspense>
  );
}
