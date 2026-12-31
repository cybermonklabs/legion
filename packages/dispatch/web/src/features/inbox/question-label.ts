import type { QueryKey } from "@tanstack/react-query";
import { type ReactNode, useRef } from "react";

import { askThreadQuery } from "../../api/queries";
import type { DisplayTree } from "../../api/types";
import { approvalDocuments } from "../doc/form-refusals";
import { usePlainHeadline } from "../refs/plain-text";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { askIssueKey, type OwnedAsk } from "./ask-name";
import { askDocumentReadKeys } from "./list-row";

interface Question {
  readonly id: string;
  readonly issue_key: string | null;
  readonly question: string;
  readonly question_document?: string | null;
  readonly question_tree?: DisplayTree;
}

export function askLabelReadKeys(ask: OwnedAsk): QueryKey[] {
  const reads: QueryKey[] = [askThreadQuery(ask.id).queryKey];
  const issue = askIssueKey(ask);
  if (issue !== null) reads.push(["issue", issue]);
  const documents = new Set([
    ask.artifact_id,
    ask.block_artifact?.id,
    ask.question_document,
    ask.approval?.artifact_id,
    ...approvalDocuments(ask.approval).map(({ artifact_id }) => artifact_id),
  ]);
  for (const id of documents) {
    if (id != null) reads.push(...askDocumentReadKeys(ask, id));
  }
  return reads;
}

export function useQuestionLabel(ask: Question): { line: () => string; reads: ReactNode } {
  const { reads, text } = usePlainHeadline(ask.question_tree, ask.question, {
    taskComments: WHOLE_TEXT,
    source: textSourceOf("ask", ask.id, ask.issue_key, ask.question_document),
    surface: "write-label",
  });
  const latest = useRef(ask.question);
  latest.current = text?.text ?? ask.question;
  return { line: () => latest.current, reads };
}
