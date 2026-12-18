import type { ReactNode } from "react";
import { useParams } from "react-router-dom";

import { useAddressParams } from "../../lib/page-address";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { KeptEditsView } from "./KeptEdits";
import { KEPT_EDITS_LINE } from "./kept-rows";

/** The page under the Inbox of the edits this browser keeps and cannot send: the list of their
 *  documents at `/unsent-edits`, and one document's panel at `/unsent-edits/<artifactId>`, where
 *  `?waiting=read-only` adds the rows that wait only because the document is read-only. */
export function KeptEditsPage(): ReactNode {
  useDocumentTitle(`${KEPT_EDITS_LINE} · Dispatch`);
  const { artifactId } = useParams();
  const search = useAddressParams();
  return (
    <KeptEditsView
      artifactId={artifactId}
      waitingReadOnly={search.get("waiting") === "read-only"}
    />
  );
}
