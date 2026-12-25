import type { ReactNode } from "react";
import { useParams } from "react-router-dom";

import { useAddressParams } from "../../lib/page-address";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { KeptEditsView } from "./KeptEdits";
import { KEPT_EDITS_LINE } from "./kept-rows";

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
