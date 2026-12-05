import { type ReactNode, useState } from "react";

import { PanelTrigger } from "../../components/PanelTrigger";
import { usePageWords } from "../../components/tooltips";
import { LIST_TAB_HELP_LABEL } from "../issue-page/page-structure";
import { LIST_TAB_HELP } from "./textarea-list-tab";

/** The box's keyboard help, kept within the viewport by the shared panel. */
export function ListTabHelp(): ReactNode {
  const pageWords = usePageWords();
  const [open, setOpen] = useState(false);
  const name = LIST_TAB_HELP_LABEL;
  // Use label content, not title, to keep the issue page free of native tooltips.
  return (
    <span className="inline-block shrink-0" {...pageWords?.pageChrome}>
      <PanelTrigger
        appearance={{ className: "min-h-8 min-w-8 text-xs", kind: "class" }}
        label={
          <>
            <span aria-hidden="true">?</span>
            <span className="sr-only">{name}</span>
          </>
        }
        onOpenChange={setOpen}
        open={open}
        panelLabel={name}
      >
        {() => (
          <p className="p-2" {...pageWords?.pageChrome}>
            {LIST_TAB_HELP}
          </p>
        )}
      </PanelTrigger>
    </span>
  );
}
