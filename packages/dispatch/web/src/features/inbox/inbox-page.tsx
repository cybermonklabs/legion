import type { ReactNode } from "react";
import { KeptEditsLine } from "../kept-edits/KeptEdits";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useInboxFillsViewport } from "./fills-viewport";
import { Inbox } from "./Inbox";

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
