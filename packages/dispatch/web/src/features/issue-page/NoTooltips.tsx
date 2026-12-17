import type { ReactNode } from "react";

import { type PageWords, PageWordsProvider } from "../../components/tooltips";
import { authorText, pageChrome } from "../issue/text-marks";
import { PROPERTY_LABELS } from "./page-structure";
import {
  ANSWER_LINES,
  AUTHOR_KIND_WORDS,
  CONTROL_LABELS,
  issueStatusWord,
  STATE_LINES,
} from "./page-words";

/** The words and marks shared controls and list marks draw, from the page's one list.
 *  `NoTooltips` provides them to shared controls. Page-only forms take them explicitly so their
 *  words and marks stay the same outside that context. `PageWords` checks every entry's type. */
export const PAGE_WORDS: PageWords = {
  ANSWER_LINES,
  AUTHOR_KIND_WORDS,
  CONTROL_LABELS,
  PROPERTY_LABELS,
  STATE_LINES,
  authorText,
  issueStatusWord,
  pageChrome,
};

/**
 * The issue page's surface: every shared control inside draws no `title`, draws the fact a
 * `title` held as visible text or as its accessible name, and says the page's words with their
 * marks (`components/tooltips.tsx`). A part that fills a slot of the page wraps what it draws
 * in this.
 *
 * It imports the page's word list, so only the lazily loaded page imports it: no file that
 * today's pages load names this module.
 */
export function NoTooltips({ children }: { children: ReactNode }): ReactNode {
  return <PageWordsProvider words={PAGE_WORDS}>{children}</PageWordsProvider>;
}
