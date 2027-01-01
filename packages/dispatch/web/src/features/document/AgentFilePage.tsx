import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { usePageAddress } from "../../lib/page-address";
import { ArtifactNotFound, ArtifactQueryStates } from "../artifacts/ArtifactQueryStates";
import { useFilePageReads } from "../artifacts/useFileBytes";
import { useComparison } from "../artifacts/VersionComparison";
import { agentArtifactQuery } from "../refs/reference-queries";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { type AgentArtifactRoute, parseAgentArtifactPath } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { FileContent, FilePage } from "./FilePage";

function AgentFile({ route }: { readonly route: AgentArtifactRoute }): ReactNode {
  const query = agentArtifactQuery(route.session, route.slug);
  const artifact = useQuery(query);
  const read = usePageRead(query.queryKey, artifact);
  const reads = useFilePageReads(artifact.data, route.version, read);
  const comparison = useComparison(artifact.data, route.version);
  usePageReadsPending(artifact.isPending);
  useDocumentTitle(
    artifact.data === undefined || reads.some(({ kind }) => kind === "refused")
      ? "Dispatch"
      : `${artifact.data.name} · Dispatch`
  );

  if (artifact.data === undefined || read.replaced) {
    return read.error instanceof ApiError && read.error.status === 404 ? (
      <ArtifactNotFound
        label="Artifact not found"
        linkText="Back to agents"
        reads={[read]}
        to="/agents"
      />
    ) : (
      <ArtifactQueryStates
        errorMessage="Could not load this artifact."
        loadingLabel="Loading artifact…"
        query={read}
      />
    );
  }
  const file = { artifact: artifact.data, comparison, version: route.version };
  return (
    <FilePage {...file} read={query.queryKey} reads={reads} what="this artifact">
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
