import { type ReactNode, useRef } from "react";
import type { DisplayTree } from "../../api/types";
import { plainHeadlineText } from "../refs/markdown-engine";
import { usePlainHeadline } from "../refs/plain-text";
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
  // biome-ignore lint/plugin/free-element-prop: it draws nothing, it only loads the names that the question refers to
  reads: ReactNode;
} {
  const { reads, text } = usePlainHeadline(ask.question_tree, ask.question, {
    taskComments: WHOLE_TEXT,
    source: textSourceOf("ask", ask.id, ask.issue_key, ask.question_document),
    surface: "write-label",
  });
  const latest = useRef(ask.question);
  latest.current = plainHeadlineText(text) ?? ask.question;
  return { line: () => latest.current, reads };
}
