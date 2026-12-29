import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { api, isSubscriberNotFound, removedEvenIfGone } from "../../api/client";
import { readFailed, usePageRead } from "../../api/page-error";
import { readWithinBound } from "../../api/read-bound";
import type { Artifact } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { SectionError } from "../../components/SectionError";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactBlobView, ArtifactHeader } from "../artifacts/ArtifactHeader";
import { ArtifactNotFound, ArtifactQueryStates } from "../artifacts/ArtifactQueryStates";
import { DeletedDocumentRoute } from "../artifacts/DeletedDocument";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { useCachedAgentText } from "../refs/AgentName";
import { buildProjectPath, parseProjectPath } from "../refs/page-routes";
import { ReferencedBy } from "../refs/ReferencedBy";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { buildDispatchReference, documentRoute as documentReferenceRoute } from "../refs/routes";
import { firstHighlightTerm } from "../search/search-model";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { projectArtifactQuery, useProjectArtifact } from "./useProjectArtifact";

function DocumentSubscribers({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const queryClient = useQueryClient();
  const subscribers = useQuery({
    queryKey: ["subscribers", artifact.id],
    queryFn: () => api.getArtifactSubscribers(artifact.id),
  });
  const subscribersRead = usePageRead(["subscribers", artifact.id], subscribers);
  const agentText = useCachedAgentText();
  const unsubscribe = useKeyedWrite({
    label: ({ name, sessionId }: { artifactId: string; name: string; sessionId: string }) =>
      `${agentText.sessionText(sessionId, subscribers.data?.find((row) => row.session_id === sessionId)?.title)} unsubscribed from ${name}`,
    method: "DELETE",
    write: async ({ artifactId, sessionId }, bounds) => {
      await removedEvenIfGone(
        api.unsubscribeArtifactSession(artifactId, sessionId, bounds),
        isSubscriberNotFound
      );
    },
    reread: ({ artifactId }) =>
      readWithinBound(queryClient.invalidateQueries({ queryKey: ["subscribers", artifactId] })),
  });

  return (
    <>
      <SubscribedAgents
        onUnsubscribe={(sessionId) =>
          unsubscribe.mutate({ artifactId: artifact.id, name: artifact.name, sessionId })
        }
        ownerLabel={`${artifact.project}/${artifact.slug}`}
        subscribers={readFailed(subscribers) ? [] : (subscribers.data ?? [])}
        unsubscribing={unsubscribe.isPending ? unsubscribe.variables?.sessionId : undefined}
      />
      {readFailed(subscribers) ? (
        <SectionError
          error={subscribers.error}
          message="Subscribed agents unavailable — Envoy listener unreachable."
          reads={[subscribersRead]}
        />
      ) : null}
      {unsubscribe.isError ? (
        <QueryError
          message={
            stoppedNote(
              unsubscribe,
              `this agent's unsubscribe from “${(unsubscribe.variables ?? artifact).name}”`,
              "made"
            ) ?? "Could not unsubscribe this agent."
          }
          onRetry={unsubscribe.retry}
          retrying={unsubscribe.isPending}
        />
      ) : null}
    </>
  );
}

export function DocumentPage(): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  const route = parseProjectPath(location.pathname, location.search);
  const documentRoute = route?.kind === "document" ? route : undefined;
  const [showDiff, setShowDiff] = useState(false);
  const [toolbar, setToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const handleToolbarChange = useCallback((next: DocumentToolbar | undefined) => {
    setToolbar(next);
    if (next === undefined) {
      setShowDiff(false);
    }
  }, []);
  const artifact = useProjectArtifact(documentRoute);
  const read = usePageRead(projectArtifactQuery(documentRoute).queryKey, artifact);
  usePageReadsPending(documentRoute !== undefined && artifact.isPending);
  useSelectionBarKeys("document");
  const query = new URLSearchParams(location.search);
  const highlightTerm = firstHighlightTerm(query.get("q") ?? "");
  const project = documentRoute?.project;
  useDocumentTitle(
    artifact.data === undefined || read.replaced || project === undefined
      ? "Dispatch"
      : `${artifact.data.name} · ${project} · Dispatch`
  );

  if (documentRoute === undefined) {
    return null;
  }
  if (artifact.data === undefined || read.replaced) {
    const notFoundLinkText = `Back to ${documentRoute.project} documents`;
    const notFoundTo = buildProjectPath({ kind: "documents", project: documentRoute.project });
    const keptEdits = (
      <KeptEditsNotFound owner={{ project: documentRoute.project }} slug={documentRoute.slug} />
    );
    return (
      <ArtifactQueryStates
        deleted={
          <DeletedDocumentRoute
            missing={
              <ArtifactNotFound
                label="Document not found"
                linkText={notFoundLinkText}
                reads={[read]}
                to={notFoundTo}
              >
                {keptEdits}
              </ArtifactNotFound>
            }
            owner={{ project: documentRoute.project }}
            slug={documentRoute.slug}
          />
        }
        errorMessage="Could not load this document."
        loadingLabel="Loading document…"
        notFoundBeside={keptEdits}
        notFoundLabel="Document not found"
        notFoundLinkText={notFoundLinkText}
        notFoundTo={notFoundTo}
        query={read}
      />
    );
  }

  const owner = {
    artifactId: artifact.data.id,
    kind: "document" as const,
    project: documentRoute.project,
    slug: documentRoute.slug,
  };
  const version = documentRoute.version;
  const item = documentRoute.item;
  const selectVersion = (nextVersion: number | null) => {
    setShowDiff(false);
    navigate(
      buildProjectPath({
        kind: "document",
        project: documentRoute.project,
        slug: documentRoute.slug,
        ...(nextVersion === null ? {} : { version: nextVersion }),
      })
    );
  };

  return (
    <section className="space-y-6">
      <RefreshFailed reads={[read]} what="this document" />
      <ArtifactHeader
        artifact={artifact.data}
        highlight={false}
        isClosed={false}
        onShowDiffChange={setShowDiff}
        read={projectArtifactQuery(documentRoute).queryKey}
        showDiff={showDiff}
        showVersionPicker
        toolbar={artifact.data.kind === "doc" ? toolbar : undefined}
        version={version}
      >
        <DocumentSubscribers artifact={artifact.data} key={artifact.data.id} />
        {artifact.data.kind === "doc" ? (
          <ArtifactDocument
            artifact={artifact.data}
            askId={item?.kind === "ask" ? item.id : undefined}
            commentId={item?.kind === "comment" ? item.id : undefined}
            highlightTerm={highlightTerm}
            isClosed={false}
            onToolbarChange={handleToolbarChange}
            onVersionChange={selectVersion}
            owner={owner}
            showDiff={showDiff}
            version={version}
          />
        ) : (
          <ArtifactBlobView artifact={artifact.data} version={version} />
        )}
      </ArtifactHeader>
      <ReferencedBy reference={buildDispatchReference(documentReferenceRoute(artifact.data))} />
    </section>
  );
}
