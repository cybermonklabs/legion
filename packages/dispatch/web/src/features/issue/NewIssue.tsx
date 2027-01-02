import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { useProjectHere } from "../conversation-tree/tree-here";
import { EarlyDialog } from "../shell/EarlyDialog";
import { useEarlyWords } from "../shell/early-words";
import { loadCreateIssue, useCreateIssue } from "./create-issue-store";

export function NewIssue({ onClose }: { onClose: () => void }): ReactNode {
  const parts = useCreateIssue();
  const [words, say] = useEarlyWords();
  const { pathname, search } = useLocation();
  const project = useProjectHere(pathname, search);
  if (parts !== undefined) return <parts.CreateIssueDialog early={words} onClose={onClose} />;
  return (
    <EarlyDialog
      field="Title"
      load={loadCreateIssue}
      maxLength={ISSUE_TITLE_MAX}
      name="Create issue"
      onClose={onClose}
      onEnter={() => {
        if (words.text.trim() !== "") say({ sendsTo: project });
      }}
      say={say}
      type="text"
      width="lg"
      words={words}
    />
  );
}
