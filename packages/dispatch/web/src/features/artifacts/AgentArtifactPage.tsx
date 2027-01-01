import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { usePageAddress } from "../../lib/page-address";
import { agentArtifactQuery } from "../refs/reference-queries";
import { parseAgentArtifactPath } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactNotFound, ArtifactQueryStates } from "./ArtifactQueryStates";
import { FilePageReads } from "./FileView";
import { useFilePageReads } from "./useFileBytes";

export function AgentArtifactPage(): ReactNode {
  const address = usePageAddress();
  const route = parseAgentArtifactPath(address.pathname, address.search);
  const artifact = useQuery({
    ...agentArtifactQuery(route?.session, route?.slug),
    enabled: route !== undefined,
  });
  const read = usePageRead(agentArtifactQuery(route?.session, route?.slug).queryKey, artifact);
  const reads = useFilePageReads(artifact.data, route?.version, read);
  useDocumentTitle(
    artifact.data === undefined || reads.some(({ kind }) => kind === "refused")
      ? "Dispatch"
      : `${artifact.data.name} · Dispatch`
  );

  if (route === undefined) {
    return <NotFoundPage backLabel="Back to agents" backTo="/agents" />;
  }
  if (artifact.data === undefined || read.replaced) {
    if (read.error instanceof ApiError && read.error.status === 404) {
      return (
        <ArtifactNotFound
          label="Artifact not found"
          linkText="Back to agents"
          reads={[read]}
          to="/agents"
        />
      );
    }
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this artifact."
        loadingLabel="Loading artifact…"
        query={read}
      />
    );
  }
  return (
    <section className="space-y-4">
      <FilePageReads reads={reads} what="this artifact">
        <ArtifactHeader
          artifact={artifact.data}
          highlight={false}
          read={agentArtifactQuery(route.session, route.slug).queryKey}
          showVersionPicker
          version={route.version}
        >
          <ArtifactBlobView artifact={artifact.data} version={route.version} />
        </ArtifactHeader>
        <ArtifactDetails artifact={artifact.data} />
      </FilePageReads>
    </section>
  );
}
