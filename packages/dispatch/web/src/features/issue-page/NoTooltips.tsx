import type { ReactNode } from "react";

import { type PageWords, PageWordsProvider } from "../../components/tooltips";
import { authorText, pageChrome } from "./page-structure";
import {
  ANSWER_LINES,
  AUTHOR_KIND_WORDS,
  CONTROL_LABELS,
  issueStatusWord,
  STATE_LINES,
} from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";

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

export function NoTooltips({
  children,
  off = true,
}: {
  children: ReactNode;
  off?: boolean;
}): ReactNode {
  return <PageWordsProvider words={off ? PAGE_WORDS : null}>{children}</PageWordsProvider>;
}
