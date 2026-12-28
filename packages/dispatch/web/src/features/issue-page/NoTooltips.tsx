import type { ReactNode } from "react";

import { type PageWords, PageWordsProvider } from "../../components/tooltips";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, AUTHOR_KIND_WORDS, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";

const WORDS: PageWords = {
  ANSWER_LINES,
  AUTHOR_KIND_WORDS,
  CONTROL_LABELS,
  PROPERTY_LABELS,
  STATE_LINES,
  authorText,
  pageChrome,
};

export function NoTooltips({ children }: { children: ReactNode }): ReactNode {
  return <PageWordsProvider words={WORDS}>{children}</PageWordsProvider>;
}
