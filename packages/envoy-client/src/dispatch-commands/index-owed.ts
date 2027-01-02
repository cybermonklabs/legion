import type { IssueCoverage } from "@legion/contracts/dispatch-api-v2";
import { dispatchDocumentRef } from "../dispatch-owner";

/** A line for each document whose newest text an answer about blocks could not count yet. */
export function indexOwedLines(owed: IssueCoverage["index_owed"]): string[] {
  if (owed === undefined) return [];
  const lines = owed.documents.map(({ issue, slug }) => {
    const document = issue === "" ? slug : dispatchDocumentRef(issue, slug);
    return `The index of ${document} is behind its text; this answer can be old.`;
  });
  if (owed.more === undefined) return lines;
  const others =
    owed.more === 1
      ? "The index of 1 other document is behind its text"
      : `The indexes of ${owed.more} other documents are behind their text`;
  return [...lines, `${others}; this answer can be old.`];
}
