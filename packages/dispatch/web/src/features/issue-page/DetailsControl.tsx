import type { ReactNode } from "react";

import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { PageButton } from "./PageButton";
import { CONTROL_LABELS } from "./page-words";

export function DetailsControl(): ReactNode {
  const details = useMarginDrawer();
  if (details === undefined) return null;
  return (
    <PageButton
      aria-expanded={details.open}
      data-dd-action-name="Issue details"
      data-testid="issue-details-control"
      {...{ [DETAILS_ATTRIBUTE]: "" }}
      onClick={() => {
        const opening = !details.open;
        if (opening) details.page?.leaveFocusOnNextOpen();
        details.setOpen(opening, "reader");
      }}
      onMouseDown={(event) => event.preventDefault()}
    >
      {CONTROL_LABELS.details}
    </PageButton>
  );
}
