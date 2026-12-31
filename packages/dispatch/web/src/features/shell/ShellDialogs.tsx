import { type ReactNode, useState } from "react";

import { usePanelParts } from "../../components/panel-parts-store";
import { EarlyDialog } from "./EarlyDialog";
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
  const parts = usePanelParts();
  const [typed, setTyped] = useState("");
  const closeCreate = () => {
    setTyped("");
    onCreateClose();
  };
  const closeHelp = () => {
    setTyped("");
    onHelpClose();
  };
  if (parts !== undefined) {
    return (
      <>
        <parts.ShortcutHelp
          initialFilter={shortcuts === null ? "" : typed}
          onClose={closeHelp}
          snapshot={shortcuts}
        />
        {creating ? <parts.CreateIssueDialog initialTitle={typed} onClose={closeCreate} /> : null}
      </>
    );
  }
  const early = { onType: setTyped, typed };
  if (creating) {
    return <EarlyDialog {...early} field="Title" name="Create issue" onClose={closeCreate} />;
  }
  return shortcuts === null ? null : (
    <EarlyDialog
      {...early}
      field="Filter shortcuts"
      name="Keyboard shortcuts"
      onClose={closeHelp}
    />
  );
}
