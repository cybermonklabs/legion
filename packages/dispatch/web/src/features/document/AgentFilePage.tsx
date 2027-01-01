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

function AgentFile({ route }: { readonly route: AgentArtifactRoute }): ReactNode {
  const artifact = useQuery(agentArtifactQuery(route.session, route.slug));
  const comparison = useComparison(artifact.data, route.version);
  usePageReadsPending(artifact.isPending);
  useDocumentTitle(
    artifact.data === undefined ? "Artifact · Dispatch" : `${artifact.data.name} · Dispatch`
  );

  if (artifact.error instanceof ApiError && artifact.error.status === 404) {
    return <ArtifactNotFound label="Artifact not found" linkText="Back to agents" to="/agents" />;
  }
  if (artifact.isPending || artifact.isError) {
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this artifact."
        loadingLabel="Loading artifact…"
        query={artifact}
      />
    );
  }
  const file = { artifact: artifact.data, comparison, version: route.version };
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
