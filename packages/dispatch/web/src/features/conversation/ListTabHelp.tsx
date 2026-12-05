import { type ReactNode, useRef, useState } from "react";

import { usePageWords } from "../../components/tooltips";
import { usePanelDismiss } from "../../components/usePanelDismiss";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { pagePaperBg } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { LIST_TAB_HELP_LABEL } from "../issue-page/page-structure";
import { LIST_TAB_HELP } from "./textarea-list-tab";

/** The box's keyboard help, without permanent instructional text beside its controls. */
export function ListTabHelp(): ReactNode {
  const pageWords = usePageWords();
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  usePanelDismiss({ onOpenChange: setOpen, open, panelRef, triggerRef });
  const name = LIST_TAB_HELP_LABEL;
  return (
    <span className="relative inline-block shrink-0" {...pageWords?.pageChrome}>
      <button
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={name}
        className="min-h-8 min-w-8 text-xs"
        onClick={() => setOpen(!open)}
        onKeyDownCapture={(event) => {
          if (!open || event.key !== "Escape" || inputMethodKey(event)) return;
          event.preventDefault();
          event.stopPropagation();
          setOpen(false);
          triggerRef.current?.focus();
        }}
        ref={triggerRef}
        type="button"
      >
        ?
      </button>
      {open ? (
        <div
          aria-label={name}
          className={`absolute bottom-full left-0 z-50 mb-2 w-64 rounded border p-3 text-sm shadow-lg ${pagePaperBg} ${pageInkText}`}
          ref={panelRef}
          role="dialog"
        >
          {LIST_TAB_HELP}
        </div>
      ) : null}
    </span>
  );
}
