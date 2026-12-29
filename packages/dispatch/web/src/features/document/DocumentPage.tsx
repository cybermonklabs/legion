import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { api } from "../../api/client";
import { readFailed, usePageRead } from "../../api/page-error";
import type { Artifact } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { SectionError } from "../../components/SectionError";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactBlobView, ArtifactHeader } from "../artifacts/ArtifactHeader";
import { ArtifactNotFound, ArtifactQueryStates } from "../artifacts/ArtifactQueryStates";
import { DeletedDocumentRoute } from "../artifacts/DeletedDocument";
import { FilePageReads } from "../artifacts/FileView";
import { useFilePageReads } from "../artifacts/useFileBytes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { unsubscribeFailure } from "../issue/unsubscribe-words";
import { subscribedDocument, useUnsubscribe } from "../issue/useUnsubscribe";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { buildProjectPath, parseProjectPath } from "../refs/page-routes";
import { ReferencedBy } from "../refs/ReferencedBy";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { buildDispatchReference, documentRoute as documentReferenceRoute } from "../refs/routes";
import { firstHighlightTerm } from "../search/search-model";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { projectArtifactQuery, useProjectArtifact } from "./useProjectArtifact";

function DocumentSubscribers({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const subscribers = useQuery({
    queryKey: ["subscribers", artifact.id],
    queryFn: () => api.getArtifactSubscribers(artifact.id),
  });
  const subscribersRead = usePageRead(["subscribers", artifact.id], subscribers);
  const unsubscribe = useUnsubscribe(
    subscribedDocument(artifact.id, artifact.name),
    subscribers.data
  );

  return (
    <>
      <SubscribedAgents
        onUnsubscribe={unsubscribe.mutate}
        ownerLabel={`${artifact.project}/${artifact.slug}`}
        subscribers={readFailed(subscribers) ? [] : (subscribers.data ?? [])}
        unsubscribing={unsubscribe.isPending ? unsubscribe.variables : undefined}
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
  const read = usePageRead(projectArtifactQuery(documentRoute).queryKey, artifact);
  const reads = useFilePageReads(artifact.data, documentRoute?.version, read);
  usePageReadsPending(documentRoute !== undefined && artifact.isPending);
  useSelectionBarKeys("document");
  const query = new URLSearchParams(location.search);
  const highlightTerm = firstHighlightTerm(query.get("q") ?? "");
  const project = documentRoute?.project;
  useDocumentTitle(
    artifact.data === undefined ||
      reads.some(({ kind }) => kind === "refused") ||
      project === undefined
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
      <FilePageReads reads={reads} what="this document">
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
      </FilePageReads>
    </section>
  );
}
