import type { Artifact } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { useNavigate } from "react-router-dom";
import { ApiError, api, isArtifactDeleted, subscribersIn } from "../../api/client";
import { useFilePageReads } from "../../api/file-bytes";
import { usePageRead } from "../../api/page-error";
import { QueryError } from "../../components/QueryError";
import { SectionError } from "../../components/SectionError";
import { usePageAddress } from "../../lib/page-address";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactNotFound, ArtifactQueryStates } from "../artifacts/ArtifactQueryStates";
import { DeletedDocumentRoute } from "../artifacts/DeletedDocument";
import { useComparison } from "../artifacts/VersionComparison";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { unsubscribeFailure } from "../issue/unsubscribe-words";
import { subscribedDocument, useUnsubscribe } from "../issue/useUnsubscribe";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { buildProjectPath, documentRouteOf, type ProjectDocumentRoute } from "../refs/page-routes";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { firstHighlightTerm } from "../search/search-model";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { FileContent, FilePage } from "./FilePage";
import { projectArtifactQuery, useProjectArtifact } from "./useProjectArtifact";

function DocumentSubscribers({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const subscribers = useQuery({
    queryKey: ["subscribers", artifact.id],
    queryFn: () => api.getArtifactSubscribers(artifact.id),
  });
  const subscribersRead = usePageRead(["subscribers", artifact.id], subscribers);
  const unsubscribe = useUnsubscribe(
    subscribedDocument(artifact.id, artifact.name),
    subscribersIn(subscribers.data)
  );

  return (
    <>
      <SubscribedAgents
        onUnsubscribe={unsubscribe.mutate}
        ownerLabel={`${artifact.project}/${artifact.slug}`}
        subscribers={subscribersRead.replaced ? [] : subscribersIn(subscribers.data)}
        unsubscribing={unsubscribe.isPending ? unsubscribe.variables : undefined}
      />
      {subscribersRead.replaced ? (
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

function ProjectDocument({ route }: { readonly route: ProjectDocumentRoute }): ReactNode {
  const { search } = usePageAddress();
  const navigate = useNavigate();
  const [toolbar, setToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const artifact = useProjectArtifact(route);
  const readKey = projectArtifactQuery(route).queryKey;
  const read = usePageRead(readKey, artifact);
  const reads = useFilePageReads(artifact.data, route.version, read);
  usePageReadsPending(artifact.isPending);
  const highlightTerm = firstHighlightTerm(new URLSearchParams(search).get("q") ?? "");
  const { item, project, slug, version } = route;
  const shownToolbar = artifact.data?.kind === "doc" ? toolbar : undefined;
  const comparison = useComparison(artifact.data, version, shownToolbar?.versions);
  useDocumentTitle(
    artifact.data === undefined || reads.some(({ kind }) => kind === "refused")
      ? "Dispatch"
      : `${artifact.data.name} · ${project} · Dispatch`
  );

  if (artifact.data === undefined || read.replaced) {
    const missing = (
      <ArtifactNotFound
        label="Document not found"
        linkText={`Back to ${project} documents`}
        reads={[read]}
        to={buildProjectPath({ kind: "documents", project })}
      >
        <KeptEditsNotFound owner={{ project }} slug={slug} />
      </ArtifactNotFound>
    );
    if (isArtifactDeleted(read.error)) {
      return (
        <DeletedDocumentRoute owner={{ project }} slug={slug}>
          {missing}
        </DeletedDocumentRoute>
      );
    }
    if (read.error instanceof ApiError && read.error.status === 404) return missing;
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this document."
        loadingLabel="Loading document…"
        query={read}
      />
    );
  }

  const file = { artifact: artifact.data, comparison, version };
  return (
    <FilePage {...file} read={readKey} reads={reads} toolbar={shownToolbar} what="this document">
      <DocumentSubscribers artifact={artifact.data} key={artifact.data.id} />
      <FileContent {...file}>
        {artifact.data.kind === "doc" ? (
          <ArtifactDocument
            artifact={artifact.data}
            askId={item?.kind === "ask" ? item.id : undefined}
            closeComparison={comparison.pair === undefined ? undefined : comparison.toggle}
            commentId={item?.kind === "comment" ? item.id : undefined}
            factsInHeader
            highlightTerm={highlightTerm}
            isClosed={false}
            onToolbarChange={setToolbar}
            onVersionChange={(next) =>
              navigate(
                buildProjectPath({
                  kind: "document",
                  project,
                  slug,
                  ...(next === null ? {} : { version: next }),
                })
              )
            }
            owner={{ artifactId: artifact.data.id, kind: "document", project, slug }}
            paragraphsActive={comparison.pair === undefined}
            showDiff={false}
            version={version}
          />
        ) : undefined}
      </FileContent>
    </FilePage>
  );
}

export function DocumentPage(): ReactNode {
  const { pathname, search } = usePageAddress();
  useSelectionBarKeys("document");
  const route = documentRouteOf(pathname, search);
  return route === undefined ? null : <ProjectDocument route={route} />;
}
