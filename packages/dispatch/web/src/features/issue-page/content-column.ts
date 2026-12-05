/**
 * The mark each view of the new issue page wears on its content column: the element that holds
 * what the view draws, at the width the view draws it. Every view draws its content at one width
 * (R24), and the browser row of that rule finds each view's column by this mark
 * (`e2e/issue-page-n-views.e2e.ts`). Its value names the column: each control of the view row by
 * its own token (`Preset`), `document` for a document opened in place of the outline, and `foot`
 * for the box at Conversation's foot.
 *
 * This module is data: it holds no React and imports nothing but a type.
 */

import type { Preset } from "./page-words";

/** The attribute a view's content column carries, whose value says which column it is. */
export const CONTENT_COLUMN_ATTRIBUTE = "data-content-column";

/** Which column the mark names: a view by its control's token, a document opened in place of the
 *  outline, or the box at Conversation's foot. */
export type ContentColumn = Preset | "document" | "foot";

/** The mark the content column `column` wears, `<div {...contentColumn("spec")}>`, so the
 *  attribute is spelled once. */
export function contentColumn(column: ContentColumn): Readonly<Record<string, string>> {
  return { [CONTENT_COLUMN_ATTRIBUTE]: column };
}
