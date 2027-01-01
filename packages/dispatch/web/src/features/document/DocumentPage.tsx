import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { useLocation, useNavigate, useParams } from "react-router-dom";

import { ApiError, api, isArtifactDeleted } from "../../api/client";
import type { Artifact } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactBlobView, ArtifactHeader, versionsNewestFirst } from "../artifacts/ArtifactHeader";
import { ArtifactNotFound, ArtifactQueryStates } from "../artifacts/ArtifactQueryStates";
import { DeletedDocumentRoute } from "../artifacts/DeletedDocument";
import { VersionComparison } from "../artifacts/VersionComparison";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { unsubscribeFailure } from "../issue/unsubscribe-words";
import { subscribedDocument, useUnsubscribe } from "../issue/useUnsubscribe";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { buildProjectPath, documentRouteOf, type ProjectDocumentRoute } from "../refs/page-routes";
import { ReferencedBy } from "../refs/ReferencedBy";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { agentArtifactQuery } from "../refs/reference-target";
import {
  type AgentArtifactRoute,
  buildDispatchReference,
  documentRoute,
  parseAgentArtifactPath,
} from "../refs/routes";
import { firstHighlightTerm } from "../search/search-model";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { useProjectArtifact } from "./useProjectArtifact";

function DocumentSubscribers({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const subscribers = useQuery({
    queryKey: ["subscribers", artifact.id],
    queryFn: () => api.getArtifactSubscribers(artifact.id),
  });
  const unsubscribe = useUnsubscribe(
    subscribedDocument(artifact.id, artifact.name),
    subscribers.data
  );

  return (
    <>
      <SubscribedAgents
        onUnsubscribe={unsubscribe.mutate}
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

function FilePage({
  artifact,
  beforeText = null,
  text,
  toolbar,
  version,
}: {
  readonly artifact: Artifact;
  readonly beforeText?: ReactNode;
  readonly text?: ReactNode;
  readonly toolbar?: DocumentToolbar | undefined;
  readonly version: number | undefined;
}): ReactNode {
  const { pathname, search } = useLocation();
  const address = `${pathname}${search}`;
  const [compared, setCompared] = useState({ address, open: false });
  if (compared.address !== address) setCompared({ address, open: false });
  const comparing = compared.open;

  return (
    <section className="space-y-6">
      <ArtifactHeader
        artifact={artifact}
        comparison={{
          open: comparing,
          toggle: () => setCompared({ address, open: !comparing }),
        }}
        highlight={false}
        showVersionPicker
        toolbar={toolbar}
        version={version}
      >
        {beforeText}
        {comparing ? (
          <VersionComparison
            artifact={artifact}
            version={version}
            versions={toolbar?.versions ?? versionsNewestFirst(artifact.versions)}
          />
        ) : null}
        {text !== undefined ? (
          <div hidden={comparing}>{text}</div>
        ) : comparing ? null : (
          <ArtifactBlobView artifact={artifact} factsInHeader version={version} />
        )}
      </ArtifactHeader>
      <ReferencedBy reference={buildDispatchReference(documentRoute(artifact))} />
    </section>
  );
}

function AgentFile({ route }: { readonly route: AgentArtifactRoute }): ReactNode {
  const artifact = useQuery(agentArtifactQuery(route.session, route.slug));
  usePageReadsPending(artifact.isPending);
  useDocumentTitle(
    artifact.data === undefined ? "Artifact · Dispatch" : `${artifact.data.name} · Dispatch`
  );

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
  return <FilePage artifact={artifact.data} version={route.version} />;
}

function ProjectDocument({ route }: { readonly route: ProjectDocumentRoute }): ReactNode {
  const { search } = useLocation();
  const navigate = useNavigate();
  const [toolbar, setToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const artifact = useProjectArtifact(route);
  usePageReadsPending(artifact.isPending);
  const highlightTerm = firstHighlightTerm(new URLSearchParams(search).get("q") ?? "");
  const { item, project, slug, version } = route;
  useDocumentTitle(
    artifact.data === undefined
      ? "Document · Dispatch"
      : `${artifact.data.name} · ${project} · Dispatch`
  );

  if (artifact.isPending || artifact.isError) {
    const missing = (
      <ArtifactNotFound
        label="Document not found"
        linkText={`Back to ${project} documents`}
        to={buildProjectPath({ kind: "documents", project })}
      >
        <KeptEditsNotFound owner={{ project }} slug={slug} />
      </ArtifactNotFound>
    );
    if (isArtifactDeleted(artifact.error)) {
      return (
        <DeletedDocumentRoute owner={{ project }} slug={slug}>
          {missing}
        </DeletedDocumentRoute>
      );
    }
    if (artifact.error instanceof ApiError && artifact.error.status === 404) return missing;
    return (
      <ArtifactQueryStates
        errorMessage="Could not load this document."
        loadingLabel="Loading document…"
        query={artifact}
      />
    );
  }

  const isDoc = artifact.data.kind === "doc";
  return (
    <FilePage
      artifact={artifact.data}
      beforeText={<DocumentSubscribers artifact={artifact.data} key={artifact.data.id} />}
      text={
        isDoc ? (
          <ArtifactDocument
            artifact={artifact.data}
            askId={item?.kind === "ask" ? item.id : undefined}
            commentId={item?.kind === "comment" ? item.id : undefined}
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
            showDiff={false}
            version={version}
          />
        ) : undefined
      }
      toolbar={isDoc ? toolbar : undefined}
      version={version}
    />
  );
}

export function DocumentPage(): ReactNode {
  const { pathname, search } = useLocation();
  const { sessionId } = useParams();
  useSelectionBarKeys("document");
  const agentFile = parseAgentArtifactPath(pathname, search);
  if (agentFile !== undefined) return <AgentFile route={agentFile} />;
  const document = documentRouteOf(pathname, search);
  if (document !== undefined) return <ProjectDocument route={document} />;
  return sessionId === undefined ? null : (
    <NotFoundPage backLabel="Back to agents" backTo="/agents" />
  );
}
