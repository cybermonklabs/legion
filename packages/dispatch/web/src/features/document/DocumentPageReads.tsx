import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { projectArtifactQuery } from "../../api/queries";
import { ProofDocumentReads } from "../doc/ProofDocumentReads";
import type { ProjectDocumentRoute } from "../refs/page-routes";

/**
 * The reads a project's document page (`DocumentPage`) makes as it mounts, started while the
 * page's code is still on its way (`features/shell/PageReads.tsx`): the editor's admission read
 * of the document `route` names, where the page draws it as a live document - a `doc` kind
 * (`ProofDocumentReads`). It draws nothing. The document is read from the cache alone, as the
 * landing put it there: the page holds every other read behind that one (`useProjectArtifact`),
 * so where the cache does not hold it the page's reads go out once the page has read it. Its
 * margin's reads are the margin's own (`MarginCardReads`).
 */
export function DocumentPageReads({ route }: { route: ProjectDocumentRoute }): ReactNode {
  const artifact = useQuery({ ...projectArtifactQuery(route), enabled: false }).data;
  return artifact?.kind === "doc" ? <ProofDocumentReads artifactId={artifact.id} /> : null;
}
