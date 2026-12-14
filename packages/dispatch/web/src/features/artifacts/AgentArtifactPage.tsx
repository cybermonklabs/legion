import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { usePageAddress } from "../../lib/page-address";
import { agentArtifactQuery } from "../refs/reference-target";
import { parseAgentArtifactPath } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactQueryStates } from "./ArtifactQueryStates";

/**
 * An artifact of an agent's conversation - a picture someone pasted into a direct message on the
 * Agents page, or one the agent sent back - at `/agents/<session id>/artifacts/<slug>[?v=N]`, in
 * the shape of an issue artifact's page: the picture (a file's name and size otherwise) at the
 * picked version, then its versions. Clearing the conversation hides the message that carried it,
 * never this page.
 */
export function AgentArtifactPage(): ReactNode {
  const address = usePageAddress();
  const route = parseAgentArtifactPath(address.pathname, address.search);
  const artifact = useQuery({
    ...agentArtifactQuery(route?.session, route?.slug),
    enabled: route !== undefined,
  });
  // The title bar holds no markup, so an artifact's name goes in as the characters it is; the
  // reading list's `agent-artifact-page-title` (`DISPATCH_READING_SURFACES`) says why.
  useDocumentTitle(
    artifact.data === undefined ? "Artifact · Dispatch" : `${artifact.data.name} · Dispatch`
  );

  if (route === undefined) {
    return <NotFoundPage backLabel="Back to agents" backTo="/agents" />;
  }
  if (artifact.isPending || artifact.isError) {
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this artifact."
        loadingLabel="Loading artifact…"
        notFoundLabel="Artifact not found"
        notFoundLinkText="Back to agents"
        notFoundTo="/agents"
        query={artifact}
        queryKey={agentArtifactQuery(route.session, route.slug).queryKey}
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
