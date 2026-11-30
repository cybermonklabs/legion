import type { DispatchReadingSurface } from "@legion/contracts";
import { type ReactNode, useLayoutEffect, useMemo, useState } from "react";

import type { DisplayTree, ReferenceQuestions } from "../../api/types";
import { useHeadlineNow } from "../refs/headline-now";
import {
  citedReferences,
  headlineNow,
  type MarkdownHeadline,
  type ReferenceNaming,
  useMarkdownHeadline,
} from "../refs/markdown-engine";
import { useNameLookup, useOwnNameReadsWhereUnread } from "../refs/plain-text";
import { useProjectKeys } from "../refs/project-keys";
import { questionReferences, questionsQuery, useReferenceQuery } from "../refs/reference-target";
import type { TextSource } from "../refs/text-references";
import { useRowProjectKeys } from "./row-reads";

/**
 * One line of plain text for a row (`plain-text.tsx`'s `usePlainHeadline`), built on today's
 * projection, unchanged (`useMarkdownHeadline`, `headlineNow`): a chip's target, a folded row's
 * first line, a parent's line under a filter, and a decision's heading and the words its Change
 * quotes, which name their record (`source`). Today's projection mounted, in every line, a read
 * of the projects list and a query observer for the record's question map, which watched no query
 * in a line that names no record: two subscriptions a line, repeated by every row of a view (the
 * architect's ruling on the leave's split). Here the line reads the projects list from the view's
 * owner (`useRowProjectKeys`), mounts the question map's read only for a line that names its
 * record (`QuestionMapRead`), and names its references by the one rule every plain line names one
 * by, through today's helpers, imported from today's projection (`plain-text.tsx`'s
 * `useNameLookup`, and `useOwnNameReadsWhereUnread`, its own reads mounted only where one is
 * unread), so the two lines name a reference by one code.
 */

/** The references of a line the projection has not answered for yet: none. */
const NO_ADDRESSES: readonly string[] = [];

/** How a row asks for its line (`plain-text.tsx`'s `PlainHeadlineOptions`). */
export interface RowHeadlineOptions {
  /** Reads the text's first line alone rather than the whole of it (`useMarkdownHeadline`). */
  readonly firstLine?: boolean;
  /** The issue the record holding the text is on, by which a role in it is read (`RecordIssue`),
   *  for a line that names no `source`. A `source` names its own issue. */
  readonly issue?: string | undefined;
  /** The most characters the line holds; the whole text where it is left out. */
  readonly max?: number;
  /** The record the text is, whose document's question map names a `#id` in it, as a rendered
   *  body of the same record names one; a line of no named record, a row's own line, reads a
   *  `#id` as written. */
  readonly source?: TextSource;
  /** The row of the reading list this line is drawn on (`DISPATCH_READING_SURFACES`), which the
   *  projection reads nothing of. */
  readonly surface?: DispatchReadingSurface;
}

/**
 * `usePlainHeadline` for a row (`RowHeadlineOptions`), as today's projection reads a line: two
 * passes over a line that holds a reference, one over the rest; `text` undefined until the engine
 * has answered; `reads` drawing nothing, mounted wherever the line is drawn; and under
 * `HeadlineNow` the tree's line read in the render where the engine has loaded. A `#id` in a line
 * that names its record (`source`) reads by its document's question map, asked once the
 * projection says the line holds one, as today's line reads it; in any other line it reads as
 * written. The projects list is the view's owner's where one stands above, else the line's own
 * read.
 */
export function useRowHeadline(
  tree: DisplayTree | undefined,
  markdown: string | undefined,
  { firstLine = false, issue, max = Number.POSITIVE_INFINITY, source }: RowHeadlineOptions = {}
): { reads: ReactNode; text: MarkdownHeadline | undefined } {
  const lookup = useNameLookup();
  // Asked once the projection says the line holds a `#id`, which is after it mounted, and only
  // for a line that names its record (`QuestionMapRead`), which tells its answer here.
  const [asksQuestions, setAsksQuestions] = useState(false);
  const [questionMap, setQuestionMap] = useState<ReferenceQuestions | undefined>(undefined);
  const questions = useMemo(() => questionReferences(questionMap), [questionMap]);
  const cited = useMemo(
    () => (markdown === undefined ? undefined : citedReferences(markdown, questions)),
    [markdown, questions]
  );
  const projects = useRowProjectKeys(useProjectKeys);
  const names = lookup.names;
  const naming = useMemo<ReferenceNaming>(
    () => ({ cited, names, projects, questions }),
    [cited, names, projects, questions]
  );
  const text = useMarkdownHeadline(tree, max, markdown, naming, firstLine);
  const asks = source !== undefined && text?.questions === true;
  // In the layout phase of the commit whose projection found the `#id`, before it is painted.
  useLayoutEffect(() => {
    if (asks) setAsksQuestions(true);
  }, [asks]);
  // The line's own reads, mounted only where one of its references is unread.
  const nameReads = useOwnNameReadsWhereUnread(
    text?.addresses ?? NO_ADDRESSES,
    source?.issue ?? issue,
    lookup
  );
  // A line that names its record holds its own reads inside its question map's read, so the
  // two are one element where they stand among the line's others, and no fragment.
  const reads =
    source === undefined ? (
      nameReads
    ) : (
      <QuestionMapRead asks={asksQuestions} onAnswer={setQuestionMap} source={source}>
        {nameReads}
      </QuestionMapRead>
    );
  // Read in the render only under `HeadlineNow`, and only until the engine's own line has landed.
  const drawsNow = useHeadlineNow();
  const now = useMemo(
    () =>
      drawsNow && text === undefined && tree !== undefined
        ? headlineNow(tree, max, naming, firstLine)
        : undefined,
    [drawsNow, firstLine, max, naming, text, tree]
  );
  if (now !== undefined) return { reads, text: now };
  return { reads, text };
}

/** The question map of `source`'s document, as a line that names its record reads it: by today's
 *  read of it (`useReferenceQuery`, `questionsQuery`), asked once `asks` holds. It draws its
 *  `children` alone, the line's own reads, and tells `onAnswer` each answer in the layout phase
 *  of the commit that brings it. */
function QuestionMapRead({
  asks,
  children,
  onAnswer,
  source,
}: {
  readonly asks: boolean;
  readonly children: ReactNode;
  readonly onAnswer: (answer: ReferenceQuestions | undefined) => void;
  readonly source: TextSource;
}): ReactNode {
  const answer = useReferenceQuery(asks ? questionsQuery(source) : undefined)?.data;
  useLayoutEffect(() => {
    onAnswer(answer);
  }, [answer, onAnswer]);
  return children;
}
