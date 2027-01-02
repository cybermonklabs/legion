import { Button, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { FocusFallback } from "./focus-keeper";
import { DETAILS_ATTRIBUTE, type MarginDrawerPage, useMarginDrawer } from "./margin-slot";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

const DETAILS_CONTROL = `button[${DETAILS_ATTRIBUTE}]`;

export const standingDetailsControl: FocusFallback = ({ lost }) =>
  lost.matches(DETAILS_CONTROL) ? document.querySelector<HTMLElement>(DETAILS_CONTROL) : null;

const openingControls = new WeakMap<MarginDrawerPage, HTMLElement>();

export function takeOpeningControl(page: MarginDrawerPage | undefined): HTMLElement | null {
  if (page === undefined) return null;
  const control = openingControls.get(page) ?? null;
  openingControls.delete(page);
  return control;
}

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
          const opening = !details.open;
          const page = details.page;
          if (opening && page !== undefined) {
            page.leaveFocusOnNextOpen();
            openingControls.set(page, event.currentTarget);
          }
          details.setOpen(opening, "reader");
        }}
        onMouseDown={(event) => event.preventDefault()}
        variant={variant === "quiet" ? "ghost" : "secondary"}
      >
        {CONTROL_LABELS.details}
      </Button>
    </PaletteScope>
  );
}
