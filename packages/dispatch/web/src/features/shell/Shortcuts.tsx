import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import type { ReactNode } from "react";
import type { KeyBindingDescription } from "../../hooks/keymap";
import { EarlyDialog } from "./EarlyDialog";
import { useEarlyWords } from "./early-words";
import { loadShortcutHelp, useShortcutHelp } from "./shortcut-help-store";

export function Shortcuts({
  onClose,
  snapshot,
}: {
  onClose: () => void;
  snapshot: readonly KeyBindingDescription[] | null;
}): ReactNode {
  const parts = useShortcutHelp();
  const [words, say] = useEarlyWords(snapshot !== null);
  if (parts !== undefined) {
    return <parts.ShortcutHelp early={words} onClose={onClose} snapshot={snapshot} />;
  }
  return snapshot === null ? null : (
    <EarlyDialog
      field="Filter shortcuts"
      load={loadShortcutHelp}
      maxLength={SEARCH_QUERY_MAX}
      name="Keyboard shortcuts"
      onClose={onClose}
      say={say}
      type="search"
      width="2xl"
      words={words}
    />
  );
}
