import type { AskWithTrees, IssueAskRow } from "@legion/contracts";
import type { ReactNode } from "react";
import { AskBody, type AskBodyProps } from "../ask-body/AskBody";
import type { AskPalette } from "../ask-body/ask-text";
import { getAskThread, rewriteAsk } from "../ask-body/ask-writes";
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
  const form = useAskAnswerForm({
    ask,
    getAskThread,
    readThread: false,
  });
  return (
    <div {...authorText}>
      {}
      <CachedNaming.Provider value={true}>
        <AskBody
          agentNames="cache"
          ask={ask}
          documentLink
          form={form}
          frame="card"
          kindWords
          marks={textMarks}
          palette={palette}
          quote={quote}
          renderText={rowText}
          rewrite={rewriteAsk}
        />
      </CachedNaming.Provider>
    </div>
  );
}
