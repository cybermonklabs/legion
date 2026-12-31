import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { useProjectHere } from "../conversation-tree/tree-here";
import { useDialogParts } from "./dialog-parts-store";
import { EarlyDialog } from "./EarlyDialog";
import { useEarlyWords } from "./early-words";
import type { KeyBindingDescription } from "./keymap";

export function ShellDialogs({
  creating,
  onCreateClose,
  onHelpClose,
  shortcuts,
}: {
  creating: boolean;
  onCreateClose: () => void;
  onHelpClose: () => void;
  shortcuts: readonly KeyBindingDescription[] | null;
}): ReactNode {
  return (
    <>
      <Shortcuts onClose={onHelpClose} snapshot={shortcuts} />
      {creating ? <NewIssue onClose={onCreateClose} /> : null}
    </>
  );
}

function Shortcuts({
  onClose,
  snapshot,
}: {
  onClose: () => void;
  snapshot: readonly KeyBindingDescription[] | null;
}): ReactNode {
  const parts = useDialogParts();
  const [words, say] = useEarlyWords();
  if (parts !== undefined) {
    return <parts.ShortcutHelp early={words} onClose={onClose} snapshot={snapshot} />;
  }
  return snapshot === null ? null : (
    <EarlyDialog
      field="Filter shortcuts"
      maxLength={SEARCH_QUERY_MAX}
      name="Keyboard shortcuts"
      onClose={onClose}
      say={say}
      type="search"
      words={words}
    />
  );
}

function NewIssue({ onClose }: { onClose: () => void }): ReactNode {
  const parts = useDialogParts();
  const [words, say] = useEarlyWords();
  const { pathname, search } = useLocation();
  const project = useProjectHere(pathname, search);
  if (parts !== undefined) return <parts.CreateIssueDialog early={words} onClose={onClose} />;
  return (
    <EarlyDialog
      field="Title"
      maxLength={ISSUE_TITLE_MAX}
      name="Create issue"
      onClose={onClose}
      say={say}
      sendsTo={project}
      type="text"
      words={words}
    />
  );
}
