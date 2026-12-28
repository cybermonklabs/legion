import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { useErrorReplaces } from "../../api/page-error";
import { RefreshFailed } from "../../components/RefreshFailed";
import { usePageAddress } from "../../lib/page-address";
import { agentArtifactQuery } from "../refs/reference-target";
import { parseAgentArtifactPath } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactQueryStates } from "./ArtifactQueryStates";

export function AgentArtifactPage(): ReactNode {
  const address = usePageAddress();
  const route = parseAgentArtifactPath(address.pathname, address.search);
  const artifact = useQuery({
    ...agentArtifactQuery(route?.session, route?.slug),
    enabled: route !== undefined,
  });
  const replaced = useErrorReplaces(agentArtifactQuery(route?.session, route?.slug).queryKey)(
    artifact
  );
  useDocumentTitle(
    artifact.data === undefined || replaced ? "Dispatch" : `${artifact.data.name} · Dispatch`
  );

  if (route === undefined) {
    return <NotFoundPage backLabel="Back to agents" backTo="/agents" />;
  }
  if (artifact.isPending || replaced) {
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this artifact."
        loadingLabel="Loading artifact…"
        notFoundLabel="Artifact not found"
        notFoundLinkText="Back to agents"
        notFoundTo="/agents"
        query={artifact}
      />
    );
  }
  return (
    <section className="space-y-4">
      <RefreshFailed reads={[artifact]} what="this artifact" />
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
    </section>
  );
}
