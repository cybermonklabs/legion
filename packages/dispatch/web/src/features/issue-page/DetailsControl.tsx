import { Button, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { FocusFallback } from "./focus-keeper";
import {
  DETAILS_ATTRIBUTE,
  DETAILS_CONTROL,
  noteOpeningControl,
  pressOpens,
  useMarginDrawer,
} from "./margin-slot";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

export const standingDetailsControl: FocusFallback = ({ lost }) =>
  lost.matches(DETAILS_CONTROL) ? document.querySelector<HTMLElement>(DETAILS_CONTROL) : null;

export function DetailsControl({ variant }: { variant: "quiet" | "secondary" }): ReactNode {
  const details = useMarginDrawer();
  if (details === undefined) return null;
  return (
    <PaletteScope name="page">
      <Button
        {...pageChrome}
        aria-expanded={details.open}
        data-dd-action-name="Issue details"
        data-testid="issue-details-control"
        {...{ [DETAILS_ATTRIBUTE]: "" }}
        onClick={(event) => {
          if (document.activeElement === null || document.activeElement === document.body) {
            event.currentTarget.focus({ preventScroll: true });
          }
          const page = details.page;
          if (!details.open && page !== undefined) {
            page.leaveFocusOnNextOpen();
            noteOpeningControl(page, event.currentTarget);
          }
          details.setOpen(pressOpens(details), "reader");
        }}
        onMouseDown={(event) => event.preventDefault()}
        variant={variant === "quiet" ? "ghost" : "secondary"}
      >
        {CONTROL_LABELS.details}
      </Button>
    </PaletteScope>
  );
}
