import type { DisplayTree } from "@legion/contracts";
import { useInsertionEffect, useRef } from "react";
import { plainHeadlineText } from "../refs/markdown-engine";
import { type PlainHeadlineReads, usePlainHeadline } from "../refs/plain-text";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";

interface Question {
  readonly id: string;
  readonly issue_key: string | null;
  readonly question: string;
  readonly question_document?: string | null;
  readonly question_tree?: DisplayTree;
}

export function useQuestionLabel(ask: Question): {
  line: () => string;
  reads: PlainHeadlineReads;
} {
  const { reads, text } = usePlainHeadline(ask.question_tree, ask.question, {
    taskComments: WHOLE_TEXT,
    source: textSourceOf("ask", ask.id, ask.issue_key, ask.question_document),
    surface: "write-label",
  });
  const label = plainHeadlineText(text) ?? ask.question;
  const latest = useRef(label);
  useInsertionEffect(() => {
    latest.current = label;
  });
  return { line: () => latest.current, reads };
}
