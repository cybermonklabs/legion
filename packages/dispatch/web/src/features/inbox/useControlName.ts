import type { DisplayTree } from "../../api/types";
import { usePlainHeadline } from "../refs/plain-text";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { type AskOrdinal, askIssueKey, controlName, type NamedAsk } from "./ask-name";

export function useControlName(
  ask: NamedAsk & {
    readonly question_document?: string | null;
    readonly question_tree?: DisplayTree;
  },
  ordinal: AskOrdinal | undefined,
  redacted?: string
) {
  const { reads, text } = usePlainHeadline(
    redacted === undefined ? ask.question_tree : undefined,
    redacted === undefined ? ask.question : undefined,
    {
      taskComments: WHOLE_TEXT,
      ...(redacted === undefined
        ? { source: textSourceOf("ask", ask.id, askIssueKey(ask), ask.question_document) }
        : {}),
      surface: "inbox-control-name",
    }
  );
  return {
    name: controlName(ask, ordinal, redacted ?? text?.text ?? ask.question),
    reads: redacted === undefined ? reads : null,
    questionTitle: redacted ?? text?.text,
  };
}
