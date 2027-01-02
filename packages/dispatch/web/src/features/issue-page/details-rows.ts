import { useCallback } from "react";

import { useDelayedFocus } from "../../components/reader-acts";
import { PHONE_VIEWPORT_QUERY } from "../../hooks/useDialog";
import { placeInView } from "../../lib/readers-place";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { freeze } from "./page-structure";
import { detailsDialogOpeningFocus } from "./reader-acts";
import { firstUsable, firstUsableIn } from "./usable-control";

export const DETAILS_ROW_ATTRIBUTE = "data-details-row";

export const DETAILS_OPENER_ATTRIBUTE = "data-details-opener";

export const detailsOpener: Readonly<Record<string, string>> = freeze({
  [DETAILS_OPENER_ATTRIBUTE]: "control",
});

export const detailsEditor: Readonly<Record<string, string>> = freeze({
  [DETAILS_OPENER_ATTRIBUTE]: "editor",
});

export type DetailsRow =
  | "advances"
  | "assignee"
  | "blocked-by"
  | "claim"
  | "collaborators"
  | "components"
  | "due-date"
  | "labels"
  | "parent"
  | "repository"
  | "route";

const MARKS_ITS_OPENER: Readonly<Record<DetailsRow, boolean>> = {
  advances: false,
  assignee: false,
  "blocked-by": false,
  claim: false,
  collaborators: false,
  components: false,
  "due-date": false,
  labels: false,
  parent: true,
  repository: false,
  route: true,
};

export const DETAILS_ROW_REQUEST_EVENT = "details-row-request";

export interface DetailsAddressRequest {
  readonly focus: AbortController;
  readonly reveal: AbortSignal;
}

export function useOpenDetailsAt(): (
  row: DetailsRow,
  press?: boolean,
  address?: DetailsAddressRequest
) => void {
  const drawer = useMarginDrawer();
  const watch = useDelayedFocus();
  return useCallback(
    (row: DetailsRow, press = false, address?: DetailsAddressRequest) => {
      if (address?.reveal.aborted === true) return;
      const landing =
        address?.focus ??
        watch(
          (into) =>
            into instanceof Element &&
            ((drawer?.open === false &&
              (into.matches(`aside[${DETAILS_ATTRIBUTE}] [data-testid="details-close"]`) ||
                detailsDialogOpeningFocus(into))) ||
              into.closest(`[${DETAILS_ROW_ATTRIBUTE}="${row}"]`) !== null)
        );
      const revealing = address?.reveal ?? landing.signal;
      const expired = landing.signal.aborted;
      if (!expired || !window.matchMedia(PHONE_VIEWPORT_QUERY).matches) {
        if (expired && drawer !== undefined && !drawer.open && !drawer.closedByReader())
          drawer.page?.leaveFocusOnNextOpen();
        drawer?.setOpen(true, address === undefined ? "reader" : "automatic");
      }
      if (drawer !== undefined) {
        document
          .querySelector<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}]`)
          ?.dispatchEvent(new CustomEvent<DetailsRow>(DETAILS_ROW_REQUEST_EVENT, { detail: row }));
      }
      requestAnimationFrame(() => {
        if (revealing.aborted) return;
        requestAnimationFrame(() => {
          if (revealing.aborted) return;
          const found = document.querySelector<HTMLElement>(
            `${drawer === undefined ? "" : `aside[${DETAILS_ATTRIBUTE}] `}[${DETAILS_ROW_ATTRIBUTE}="${row}"]`
          );
          if (found === null) {
            landing.abort();
            return;
          }
          placeInView(found, { block: "nearest" });
          if (landing.signal.aborted) return;
          landing.abort();
          if (!press) {
            firstUsableIn(found)?.focus({ preventScroll: true });
            return;
          }
          const opener = found.querySelector<HTMLElement>(`[${DETAILS_OPENER_ATTRIBUTE}]`);
          if (opener === null) {
            if (!MARKS_ITS_OPENER[row]) firstUsableIn(found)?.click();
          } else if (
            opener.getAttribute(DETAILS_OPENER_ATTRIBUTE) ===
            detailsEditor[DETAILS_OPENER_ATTRIBUTE]
          ) {
            firstUsableIn(opener)?.focus({ preventScroll: true });
          } else {
            firstUsable(opener)?.click();
          }
        });
      });
    },
    [drawer, watch]
  );
}
