import type { ReactNode } from "react";

import { useInboxFillsViewport } from "./features/inbox/fills-viewport";
import { Inbox } from "./features/inbox/Inbox";
import { KeptEditsLine } from "./features/kept-edits/KeptEdits";
import { useDocumentTitle } from "./features/shell/useDocumentTitle";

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
