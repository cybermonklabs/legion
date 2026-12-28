import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { api, unsubscribeArtifactRequest } from "../../api/client";
import { readWithinBound } from "../../api/read-bound";
import type { Artifact } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { dangerText } from "../../theme/shell-classes";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactBlobView, ArtifactHeader } from "../artifacts/ArtifactHeader";
import { ArtifactNotFound, ArtifactQueryStates } from "../artifacts/ArtifactQueryStates";
import { DeletedDocumentRoute } from "../artifacts/DeletedDocument";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { unsubscribeFailure, unsubscribeWriteName } from "../issue/unsubscribe-words";
import { subscribersOf, unsubscribeWrite } from "../issue/unsubscribe-write";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { useCachedAgentText } from "../refs/AgentName";
import { buildProjectPath, parseProjectPath } from "../refs/page-routes";
import { ReferencedBy } from "../refs/ReferencedBy";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { buildDispatchReference, documentRoute as documentReferenceRoute } from "../refs/routes";
import { firstHighlightTerm } from "../search/search-model";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { useListedWrite } from "../writes/useListedWrite";
import { useProjectArtifact } from "./useProjectArtifact";

function DocumentSubscribers({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const queryClient = useQueryClient();
  const subscribers = useQuery({
    queryKey: ["subscribers", artifact.id],
    queryFn: () => api.getArtifactSubscribers(artifact.id),
  });
  const agentText = useCachedAgentText();
  const reread = (artifactId: string) =>
    readWithinBound(queryClient.invalidateQueries({ queryKey: ["subscribers", artifactId] }));
  const press = useKeyedWrite({
    ...unsubscribeWrite,
    label: ({ name, sessionId }: { artifactId: string; name: string; sessionId: string }) =>
      unsubscribeWriteName(
        agentText.sessionText(
          sessionId,
          subscribers.data?.find((row) => row.session_id === sessionId)?.title
        ),
        name
      ),
    request: ({ artifactId, sessionId }) => unsubscribeArtifactRequest(artifactId, sessionId),
    write: ({ artifactId, sessionId }, bounds) =>
      api.unsubscribeArtifactSession(artifactId, sessionId, bounds),
    reread: ({ artifactId }) => reread(artifactId),
    subject: ({ artifactId }) => subscribersOf(artifactId),
  });
  const unsubscribe = useListedWrite(press, {
    agentOf: ({ sessionId }) => sessionId,
    reread: () => reread(artifact.id),
    subject: subscribersOf(artifact.id),
  });

  return (
    <>
      <SubscribedAgents
        onUnsubscribe={(sessionId) =>
          unsubscribe.mutate({ artifactId: artifact.id, name: artifact.name, sessionId })
        }
        ownerLabel={`${artifact.project}/${artifact.slug}`}
        subscribers={subscribers.isError ? [] : (subscribers.data ?? [])}
        unsubscribing={unsubscribe.isPending ? unsubscribe.variables : undefined}
      />
      {subscribers.isError ? (
        <QueryError
          error={subscribers.error}
          message="Subscribed agents unavailable — Envoy listener unreachable."
          onRetry={() => subscribers.refetch()}
          retrying={subscribers.isFetching}
        />
      ) : null}
      {unsubscribe.isError ? (
        <QueryError
          message={unsubscribeFailure(unsubscribe.error)}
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
  usePageReadsPending(documentRoute !== undefined && artifact.isPending);
  useSelectionBarKeys("document");
  const query = new URLSearchParams(location.search);
  const highlightTerm = firstHighlightTerm(query.get("q") ?? "");
  const project = documentRoute?.project;
  useDocumentTitle(
    artifact.data === undefined || project === undefined
      ? "Document · Dispatch"
      : `${artifact.data.name} · ${project} · Dispatch`
  );

  if (documentRoute === undefined) {
    return null;
  }
  if (artifact.isPending || artifact.isError) {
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
        query={artifact}
      />
    );
  }
  if (artifact.data === undefined) {
    return <p className={dangerText}>Could not load this document.</p>;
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
      <ArtifactHeader
        artifact={artifact.data}
        highlight={false}
        isClosed={false}
        onShowDiffChange={setShowDiff}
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
