export const ROW_MARKER_ATTRIBUTE = "data-row-marker";

export const ROW_MARKER = { [ROW_MARKER_ATTRIBUTE]: "" } as const;

export const ROW_SELECTOR = [
  "li",
  "tr",
  "article",
  '[role="row"]',
  '[role="listitem"]',
  `[${ROW_MARKER_ATTRIBUTE}]`,
].join(", ");
