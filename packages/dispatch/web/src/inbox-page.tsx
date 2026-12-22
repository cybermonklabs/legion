import type { ReactNode } from "react";

import { useInboxFillsViewport } from "./features/inbox/fills-viewport";
import { Inbox } from "./features/inbox/Inbox";
import { KeptEditsLine } from "./features/kept-edits/KeptEdits";
import { useDocumentTitle } from "./features/shell/useDocumentTitle";

/**
 * The Inbox page: the header line, control bar, list and the row the reader is reading (`Inbox`).
 * From the reading column's width, and below it while the reader has a row open, it fills the
 * viewport (`useInboxFillsViewport`); otherwise the page scrolls as one document. While this
 * browser keeps edits of a document that it cannot send, a line above it opens their list
 * (`KeptEditsLine`).
 */
export function InboxPage(): ReactNode {
  useDocumentTitle("Inbox · Dispatch");
  const fillsViewport = useInboxFillsViewport();
  return (
    <section className={fillsViewport ? "flex min-h-0 flex-1 flex-col" : undefined}>
      <KeptEditsLine />
      <Inbox header={{ kind: "page" }} />
    </section>
  );
}
