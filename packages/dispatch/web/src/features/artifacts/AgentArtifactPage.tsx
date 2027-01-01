import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError } from "../../api/client";
import { usePageAddress } from "../../lib/page-address";
import { agentArtifactQuery } from "../refs/reference-queries";
import { parseAgentArtifactPath } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactNotFound, ArtifactQueryStates } from "./ArtifactQueryStates";

export function AgentArtifactPage(): ReactNode {
  const address = usePageAddress();
  const route = parseAgentArtifactPath(address.pathname, address.search);
  const artifact = useQuery({
    ...agentArtifactQuery(route?.session, route?.slug),
    enabled: route !== undefined,
  });
  useDocumentTitle(
    artifact.data === undefined ? "Artifact · Dispatch" : `${artifact.data.name} · Dispatch`
  );

  if (route === undefined) {
    return <NotFoundPage backLabel="Back to agents" backTo="/agents" />;
  }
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
  return (
    <section className="space-y-4">
      <ArtifactHeader
        artifact={artifact.data}
        highlight={false}
        showVersionPicker
        version={route.version}
      >
        <ArtifactBlobView artifact={artifact.data} version={route.version} />
      </ArtifactHeader>
      <ArtifactDetails artifact={artifact.data} />
    </section>
  );
}
