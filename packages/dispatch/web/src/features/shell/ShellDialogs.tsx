import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { type ReactNode, useState } from "react";
import { useLocation } from "react-router-dom";

import { useProjectHere } from "../conversation-tree/tree-here";
import { scopeAtCursor } from "../search/bar-scope";
import { useBarScope } from "../search/useBarScope";
import { useDialogParts } from "./dialog-parts-store";
import { EarlyDialog } from "./EarlyDialog";
import { type EarlyWords, NOTHING_SAID, type SayEarly, useEarlyWords } from "./early-words";
import { appKeymap, DIALOG_SCOPE, type KeyBindingDescription, useKeymap } from "./keymap";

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

export function ShellSearch({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const parts = useDialogParts();
  const [words, say] = useEarlyWords();
  const [wasOpen, setWasOpen] = useState(false);
  if (open !== wasOpen) {
    setWasOpen(open);
    say({
      ...NOTHING_SAID,
      openedAt: open ? { actions: appKeymap.actions(), block: scopeAtCursor() } : undefined,
    });
  }
  useKeymap(
    DIALOG_SCOPE,
    open
      ? [
          {
            effect: "moves the reader",
            id: "search-close",
            inEditable: true,
            keys: "$mod+k",
            label: "Close search",
            run: onClose,
          },
        ]
      : []
  );
  if (parts !== undefined) {
    return <parts.SearchPalette early={words} onClose={onClose} open={open} />;
  }
  return open ? <WaitingSearch onClose={onClose} say={say} words={words} /> : null;
}

function WaitingSearch({
  onClose,
  say,
  words,
}: {
  onClose: () => void;
  say: SayEarly;
  words: EarlyWords;
}): ReactNode {
  const { header } = useBarScope("", words.openedAt);
  return (
    <EarlyDialog
      bar
      field="Search"
      name="Search"
      onClose={onClose}
      onEnter={() => say({ entered: true })}
      placeholder="Search Dispatch"
      say={say}
      type="search"
      words={words}
    >
      {header}
    </EarlyDialog>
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
      onEnter={() => {
        if (words.text.trim() !== "") say({ sendsTo: project });
      }}
      say={say}
      type="text"
      words={words}
    />
  );
}
