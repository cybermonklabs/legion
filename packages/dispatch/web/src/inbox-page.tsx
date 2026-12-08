import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { DONE_WORDS } from "./features/inbox/done-words";
import { useInboxFillsViewport } from "./features/inbox/fills-viewport";
import { Inbox } from "./features/inbox/Inbox";
import { parseInboxSearch } from "./features/inbox/inbox-route";
import { useDocumentTitle } from "./features/shell/useDocumentTitle";

/**
 * The Inbox's own head, list and opened row. From the split width, and below it while a row is
 * open, the page fills the height left under that head; otherwise it scrolls as one document.
 */
export function InboxPage(): ReactNode {
  const done = parseInboxSearch(useLocation().search).show === "done";
  useDocumentTitle(done ? `${DONE_WORDS.name} · Dispatch` : "Inbox · Dispatch");
  const fillsViewport = useInboxFillsViewport();
  return (
    <section className={fillsViewport ? "flex min-h-0 flex-1 flex-col" : undefined}>
      <Inbox header={{ kind: "page" }} />
    </section>
  );
}
