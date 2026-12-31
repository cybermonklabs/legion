import { CONTROL_LABELS } from "./page-words";

export const PAGE_SIZE = 20;

export const SHOW_MORE = new RegExp(
  `^(?:${CONTROL_LABELS.show_more}|${CONTROL_LABELS.loading_more})`,
  "u"
);

export function showMoreName(left: number | `${number}+`): string {
  return `${CONTROL_LABELS.show_more} (${left} ${CONTROL_LABELS.show_more_left})`;
}

export function loadingMoreName(left: number): string {
  return `${CONTROL_LABELS.loading_more} (${left} ${CONTROL_LABELS.show_more_left})`;
}
