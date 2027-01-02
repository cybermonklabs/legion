import type { Artifact } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import { ApiError, api, isArtifactDeleted, subscribersIn } from "../../api/client";
import { QueryError } from "../../components/QueryError";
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
import { answeredNotFound } from "../refs/reference-queries";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { firstHighlightTerm } from "../search/search-model";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { FileContent, FilePage } from "./FilePage";
import { useDocumentVersions } from "./useDocumentVersions";
import { useProjectArtifact } from "./useProjectArtifact";

function DocumentSubscribers({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const subscribers = useQuery({
    queryKey: ["subscribers", artifact.id],
    queryFn: () => api.getArtifactSubscribers(artifact.id),
  });
  const unsubscribe = useUnsubscribe(
    subscribedDocument(artifact.id, artifact.name),
    subscribersIn(subscribers.data)
  );

  return (
    <>
      <SubscribedAgents
        onUnsubscribe={unsubscribe.mutate}
        ownerLabel={`${artifact.project}/${artifact.slug}`}
        subscribers={subscribers.isError ? [] : subscribersIn(subscribers.data)}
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

function ProjectDocument({ route }: { readonly route: ProjectDocumentRoute }): ReactNode {
  const { search } = usePageAddress();
  const navigate = useNavigate();
  const [toolbar, setToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const row = useProjectArtifact(route);
  usePageReadsPending(row.isPending);
  const highlightTerm = firstHighlightTerm(new URLSearchParams(search).get("q") ?? "");
  const { item, project, slug, version } = route;
  const { afterOptions, onScrollEnd, read, versions } = useDocumentVersions(row.data, version);
  const artifact = useMemo(() => row.data && { ...row.data, versions }, [row.data, versions]);
  const comparison = useComparison(
    artifact,
    version,
    artifact && { afterOptions, count: artifact.version_count, onScrollEnd }
  );
  useDocumentTitle(
    artifact === undefined ? "Document · Dispatch" : `${artifact.name} · ${project} · Dispatch`
  );

  if (artifact === undefined || row.isError) {
    const missing = (
      <ArtifactNotFound
        label="Document not found"
        linkText={`Back to ${project} documents`}
        to={buildProjectPath({ kind: "documents", project })}
      >
        <KeptEditsNotFound owner={{ project }} slug={slug} />
      </ArtifactNotFound>
    );
    if (isArtifactDeleted(row.error)) {
      return (
        <DeletedDocumentRoute owner={{ project }} slug={slug}>
          {missing}
        </DeletedDocumentRoute>
      );
    }
    if (row.error instanceof ApiError && row.error.status === 404) return missing;
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this document."
        loadingLabel="Loading document…"
        query={row}
      />
    );
  }

  const isDoc = artifact.kind === "doc";
  const noSuchVersion = version !== undefined && answeredNotFound(read?.error);
  if (!isDoc && read !== undefined && read.data === undefined && !noSuchVersion) {
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this document."
        loadingLabel="Loading document…"
        query={read}
      />
    );
  }

  const file = { artifact, comparison, version };
  return (
    <FilePage {...file} toolbar={isDoc ? toolbar : undefined}>
      <DocumentSubscribers artifact={artifact} key={artifact.id} />
      <FileContent {...file}>
        {isDoc ? (
          <ArtifactDocument
            artifact={artifact}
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
            owner={{ artifactId: artifact.id, kind: "document", project, slug }}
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
