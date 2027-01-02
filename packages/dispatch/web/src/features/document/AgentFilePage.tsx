import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError } from "../../api/client";
import { usePageAddress } from "../../lib/page-address";
import { ArtifactNotFound, ArtifactQueryStates } from "../artifacts/ArtifactQueryStates";
import { useComparison } from "../artifacts/VersionComparison";
import { agentArtifactQuery } from "../refs/reference-queries";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { type AgentArtifactRoute, parseAgentArtifactPath } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { FileContent, FilePage } from "./FilePage";
import { useDocumentVersions } from "./useDocumentVersions";

function AgentFile({ route }: { readonly route: AgentArtifactRoute }): ReactNode {
  const row = useQuery(agentArtifactQuery(route.session, route.slug));
  const { artifact, older, unread } = useDocumentVersions(row.data, route.version);
  const comparison = useComparison(artifact, route.version, older);
  usePageReadsPending(row.isPending);
  useDocumentTitle(artifact === undefined ? "Artifact · Dispatch" : `${artifact.name} · Dispatch`);

  if (row.error instanceof ApiError && row.error.status === 404) {
    return <ArtifactNotFound label="Artifact not found" linkText="Back to agents" to="/agents" />;
  }
  if (artifact === undefined || row.isError || unread !== undefined) {
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this artifact."
        loadingLabel="Loading artifact…"
        query={row.isSuccess && unread !== undefined ? unread : row}
      />
    );
  }
  const file = { artifact, comparison, version: route.version };
  return (
    <FilePage {...file}>
      <FileContent {...file} />
    </FilePage>
  );
}

export function AgentFilePage(): ReactNode {
  const { pathname, search } = usePageAddress();
  const route = parseAgentArtifactPath(pathname, search);
  return route === undefined ? (
    <NotFoundPage backLabel="Back to agents" backTo="/agents" />
  ) : (
    <AgentFile route={route} />
  );
}
