import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import type { ReactNode } from "react";

import { useDialogParts } from "./dialog-parts-store";
import { EarlyDialog } from "./EarlyDialog";
import { useEarlyWords } from "./early-words";
import type { KeyBindingDescription } from "./keymap";

/**
 * The frame's own dialog: the keyboard shortcuts of `?`. A feature's dialog is a shell mount of
 * that feature (web/src/contributions/mount.ts).
 */
export function ShellShortcuts({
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
