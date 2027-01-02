import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "excluded",
    name: "unsent-edits",
    pattern: "/unsent-edits",
    reason:
      "It lists only the edits this browser saved and could not send, which a review browser " +
      "starts with none of, so it would show its empty state alone; the rows that fill it " +
      "review the page (e2e/kept-edits.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "unsent-edits-document",
    pattern: "/unsent-edits/:artifactId",
    reason:
      "The same page narrowed to one document's saved edits, which a review browser holds none " +
      "of (e2e/kept-edits.e2e.ts).",
  },
];
