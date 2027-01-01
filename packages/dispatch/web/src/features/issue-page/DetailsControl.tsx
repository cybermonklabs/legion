import type { ReactNode } from "react";

import type { FocusFallback } from "./focus-keeper";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { PageButton } from "./PageButton";
import { CONTROL_LABELS } from "./page-words";

const DETAILS_CONTROL = `button[${DETAILS_ATTRIBUTE}]`;

export const standingDetailsControl: FocusFallback = ({ lost }) =>
  lost.matches(DETAILS_CONTROL) ? document.querySelector<HTMLElement>(DETAILS_CONTROL) : null;

export function DetailsControl({ variant }: { variant: "quiet" | "secondary" }): ReactNode {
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
      variant={variant === "quiet" ? "ghost" : "secondary"}
    >
      {CONTROL_LABELS.details}
    </PageButton>
  );
}
