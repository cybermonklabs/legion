import type { DisplayTree } from "../../api/types";
import { plainHeadlineText } from "../refs/markdown-engine";
import { usePlainHeadline } from "../refs/plain-text";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { type AskOrdinal, askIssueKey, controlName, type NamedAsk } from "./ask-name";

export function useControlName(
  ask: NamedAsk & {
    readonly question_document?: string | null;
    readonly question_tree?: DisplayTree;
  },
  ordinal: AskOrdinal | undefined
) {
  const { reads, text } = usePlainHeadline(ask.question_tree, ask.question, {
    taskComments: WHOLE_TEXT,
    source: textSourceOf("ask", ask.id, askIssueKey(ask), ask.question_document),
    surface: "inbox-control-name",
  });
  const questionTitle = plainHeadlineText(text);
  return {
    name: controlName(ask, ordinal, questionTitle ?? ask.question),
    reads,
    questionTitle,
  };
}
