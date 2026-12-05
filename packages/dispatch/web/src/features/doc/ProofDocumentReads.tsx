import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect } from "react";

import { startAdmissionRead } from "../../api/queries";

/**
 * The editor's admission read of a live document's text (`ProofDocument`'s `admit`), started
 * while the code that draws the document is still on its way, so a late chunk delays the document
 * and adds no wave of reads (R9 of dispatch://INFRA-6276): a fresh read made after the landing
 * has answered, which the document's own admission takes, in flight or answered, rather than
 * reading again (`startAdmissionRead`, `admissionTextRead`). It draws nothing. A page's reads
 * (`features/shell/PageReads.tsx`) draw it for the one document the page draws as a live document
 * as it mounts, and for no other.
 */
export function ProofDocumentReads({ artifactId }: { artifactId: string }): ReactNode {
  const client = useQueryClient();
  useEffect(() => {
    startAdmissionRead(client, artifactId);
  }, [artifactId, client]);
  return null;
}
