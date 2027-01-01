import type { ReactNode, RefCallback } from "react";

import { useMarginDrawer, useMarginDrawsSlot } from "./margin-slot";
import { NoTooltips } from "./NoTooltips";
import { authorText } from "./page-structure";

export function IssueMarginCards({
  children,
  panelHost,
}: {
  children?: ReactNode;
  panelHost: RefCallback<HTMLElement>;
}): ReactNode {
  const drawsPanel = useMarginDrawsSlot();
  return (
    <NoTooltips>
      <div
        className={drawsPanel ? "flex min-w-0 flex-col gap-3" : "contents"}
        data-testid={drawsPanel ? "issue-margin" : undefined}
        ref={drawsPanel ? panelHost : undefined}
      >
        {}
        <div className="contents" {...authorText}>
          {useMarginDrawer()?.open === true ? children : null}
        </div>
      </div>
    </NoTooltips>
  );
}
