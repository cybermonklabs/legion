import type { ReactNode } from "react";

import { useRefusedReads } from "../../api/page-error";
import type { AskWithTrees, IssueAskRow } from "../../api/types";
import { AskBody, type AskBodyProps } from "../ask-body/AskBody";
import type { AskPalette } from "../ask-body/ask-text";
import { getAskThread, rewriteAsk } from "../ask-body/ask-writes";
import {
  approvalAnswerRefusal,
  approvalLeadRefused,
  redactedApprovalQuestion,
} from "../inbox/readable-approval";
import { useAskAnswerForm } from "../inbox/useAskAnswerForm";
import { authorText } from "../issue-page/page-structure";
import { CachedNaming } from "../refs/agent-registry";
import { rowText, textMarks } from "./row-text";

export function DashboardAskBody({
  ask,
  palette = "main",
  quote,
}: {
  ask: IssueAskRow | AskWithTrees;
  palette?: AskPalette;
  quote?: AskBodyProps["quote"];
}): ReactNode {
  const refused = useRefusedReads();
  const form = useAskAnswerForm({
    ask,
    documentRefusalOf: (current) => approvalAnswerRefusal(current, refused),
    getAskThread,
    readThread: false,
  });
  const drawn = form.completed ?? form.displayedAsk;
  const redacted = redactedApprovalQuestion(drawn, refused);
  return (
    <div {...authorText}>
      <CachedNaming.Provider value={true}>
        <AskBody
          agentNames="cache"
          ask={ask}
          documentLink={!approvalLeadRefused(drawn, refused)}
          form={redacted === undefined ? form : { ...form, questionLabel: () => redacted }}
          frame="card"
          kindWords
          marks={textMarks}
          palette={palette}
          questionOverride={redacted}
          quote={quote}
          renderText={rowText}
          rewrite={rewriteAsk}
        />
      </CachedNaming.Provider>
    </div>
  );
}
