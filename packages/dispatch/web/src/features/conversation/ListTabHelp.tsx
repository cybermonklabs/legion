import { type ReactNode, useRef, useState } from "react";

import { AnchoredPanel } from "../../components/AnchoredPanel";
import { usePageWords } from "../../components/tooltips";
import { pagePaperBg } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { LIST_TAB_HELP_LABEL } from "../issue-page/page-structure";
import { LIST_TAB_HELP } from "./textarea-list-tab";

/** The box's keyboard help, kept within the viewport by the shared panel. */
export function ListTabHelp(): ReactNode {
  const pageWords = usePageWords();
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const name = LIST_TAB_HELP_LABEL;
  return (
    <span className="inline-block shrink-0" {...pageWords?.pageChrome}>
      <button
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={name}
        className="min-h-8 min-w-8 text-xs"
        onClick={() => setOpen(!open)}
        ref={triggerRef}
        type="button"
      >
        ?
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={triggerRef}
          className={`w-64 max-w-[calc(100vw-1rem)] overflow-y-auto rounded border p-3 text-sm shadow-lg ${pagePaperBg} ${pageInkText}`}
          label={name}
          onDismiss={() => setOpen(false)}
          role="dialog"
        >
          <p {...pageWords?.pageChrome}>{LIST_TAB_HELP}</p>
        </AnchoredPanel>
      ) : null}
    </span>
  );
}
