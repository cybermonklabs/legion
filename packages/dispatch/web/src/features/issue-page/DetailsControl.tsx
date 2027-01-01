import { Button, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { FocusFallback } from "./focus-keeper";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

const DETAILS_CONTROL = `button[${DETAILS_ATTRIBUTE}]`;

export const standingDetailsControl: FocusFallback = ({ lost }) =>
  lost.matches(DETAILS_CONTROL) ? document.querySelector<HTMLElement>(DETAILS_CONTROL) : null;

export function DetailsControl({ variant }: { variant: "quiet" | "secondary" }): ReactNode {
  const details = useMarginDrawer();
  if (details === undefined || details.open !== undefined) return null;
  const control = (
    <Button
      {...pageChrome}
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
      size={variant === "quiet" ? "compact" : undefined}
      variant={variant === "quiet" ? "ghost" : "secondary"}
    >
      {CONTROL_LABELS.details}
    </Button>
  );
  return (
    <PaletteScope name="page">
      {variant === "quiet" ? (
        <span
          className="inline-flex shrink-0 *:aria-expanded:bg-surface-hover"
          data-details-quiet=""
        >
          {control}
        </span>
      ) : (
        control
      )}
    </PaletteScope>
  );
}
