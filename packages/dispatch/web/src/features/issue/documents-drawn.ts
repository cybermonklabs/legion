import type { Artifact } from "@legion/contracts";
import { useState } from "react";
import { type ConversationAsked, holdsSpecDocument } from "../conversation-tree/tree-here";
import type { ConversationPage } from "./conversation-switch";

export interface DocumentsDrawn {
  readonly spec: boolean;
  readonly treeShown: boolean;
  readonly verification: boolean;
  readonly verificationWithoutTree: boolean;
}

function useKeptOnceDrawn(
  asked: ConversationAsked,
  document: Artifact | undefined,
  drawn: boolean
): boolean {
  const opened = document === undefined ? undefined : `${document.id} ${asked ?? ""}`;
  const [kept, setKept] = useState<string>();
  if (drawn && opened !== undefined && kept !== opened) setKept(opened);
  return drawn || (opened !== undefined && kept === opened);
}

export function useDocumentsDrawn(
  { asked, views, works }: ConversationPage,
  documents: Partial<Record<"spec" | "verification", Artifact>>,
  activated: Readonly<Partial<Record<"spec" | "verification", boolean>>>
): DocumentsDrawn {
  const drawnHere = (document: Artifact | undefined) =>
    views === "today" || (views === "both" && holdsSpecDocument(document));
  const verificationWithoutTree = views === "tree" && !works;
  return {
    spec: useKeptOnceDrawn(
      asked,
      documents.spec,
      activated.spec === true && drawnHere(documents.spec)
    ),
    treeShown: views === "tree" || views === "both",
    verification: useKeptOnceDrawn(
      asked,
      documents.verification,
      activated.verification === true &&
        (verificationWithoutTree || drawnHere(documents.verification))
    ),
    verificationWithoutTree,
  };
}
