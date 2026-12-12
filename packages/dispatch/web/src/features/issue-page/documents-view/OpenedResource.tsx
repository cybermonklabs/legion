import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useState } from "react";

import { api } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import type { Artifact } from "../../../api/types";
import { QueryError } from "../../../components/QueryError";
import { linkText } from "../../../theme/shell-classes";
import { ArtifactDetails } from "../../artifacts/ArtifactDetails";
import { ArtifactDocument } from "../../artifacts/ArtifactDocument";
import {
  ArtifactBlobView,
  ArtifactHeader,
  artifactVersionUrl,
  versionsNewestFirst,
} from "../../artifacts/ArtifactHeader";
import { useHeldSendsUnder } from "../../conversation/held-sends";
import type { DocumentToolbar } from "../../doc/ProofDocument";
import { MARGIN_REPLY_SEND_KEY, marginReplySendKey, useMargin } from "../../margin/margin-context";
import { ThreadCard } from "../../margin/ThreadCard";
import { type MarginOwner, useMarginItems } from "../../margin/useMarginItems";
import { DOCUMENTS_WORDS, STATE_LINES } from "../page-words";

/** The canonical comments read, thread cards, replies and edits, scoped to this artifact. */
function DocumentComments({
  artifact,
  isClosed,
  owner,
}: {
  readonly artifact: Artifact;
  readonly isClosed: boolean;
  readonly owner: MarginOwner;
}): ReactNode {
  const { blockPlacements, markPlacements } = useMargin();
  const heldReplies = useHeldSendsUnder(MARGIN_REPLY_SEND_KEY);
  const held = useMemo(
    () =>
      new Set(
        heldReplies.flatMap((reply) =>
          reply.request.replyTo === null ? [] : [reply.request.replyTo.id]
        )
      ),
    [heldReplies]
  );
  const items = useMarginItems(
    owner,
    "comments",
    artifact,
    markPlacements,
    blockPlacements,
    undefined,
    { documentShown: true, held }
  );
  const viewer = useQuery(whoAmIQuery()).data?.login ?? "";
  const [editing, setEditing] = useState<string>();
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  const threads = [...items.threads, ...items.resolvedThreads];
  return (
    <section
      aria-label={DOCUMENTS_WORDS.document_comments}
      className="space-y-3"
      data-document-comments=""
    >
      <h3 className="text-sm font-semibold">{DOCUMENTS_WORDS.comments}</h3>
      {items.commentsPending ? (
        <p role="status">{STATE_LINES.canonical_document_comments_loading}</p>
      ) : null}
      {items.commentsError ? (
        <QueryError
          message={STATE_LINES.canonical_document_comments_failed}
          onRetry={items.retryComments}
        />
      ) : !items.commentsPending && threads.length === 0 ? (
        <p>{STATE_LINES.canonical_document_comments_empty}</p>
      ) : null}
      {threads.map((thread) => (
        <ThreadCard
          actionFailure={items.actionFailure}
          artifactSlug={artifact.slug}
          editingCommentId={editing}
          expanded={expanded.has(thread.key)}
          hovered={false}
          isClosed={isClosed}
          key={thread.key}
          onAction={(id, kind) => items.mutateItem({ id, kind })}
          onEdit={items.editComment}
          onEditingChange={setEditing}
          onRetryAction={items.retryItem}
          onToggle={() =>
            setExpanded((current) => {
              const next = new Set(current);
              if (next.has(thread.key)) next.delete(thread.key);
              else next.add(thread.key);
              return next;
            })
          }
          owner={owner}
          pendingAction={items.pendingActionIds.has(thread.root.comment.id)}
          replyMutationKey={marginReplySendKey(thread.key)}
          savingCommentEditId={undefined}
          thread={thread}
          viewerLogin={viewer}
        />
      ))}
    </section>
  );
}

/** Main-column resource, never a block/node editor. Header/history retain their canonical writes. */
export function OpenedResource({
  artifact,
  askId,
  commentId,
  isClosed,
  issueKey,
  onBack,
  onVersionChange,
  version,
}: {
  readonly artifact: Artifact;
  readonly askId?: string;
  readonly commentId?: string;
  readonly isClosed: boolean;
  readonly issueKey: string;
  readonly onBack: () => void;
  readonly onVersionChange: (version: number | null) => void;
  readonly version?: number;
}): ReactNode {
  const [showDiff, setShowDiff] = useState(false);
  const [toolbar, setToolbar] = useState<DocumentToolbar>();
  const owner = useMemo<MarginOwner>(() => ({ key: issueKey, kind: "issue" }), [issueKey]);
  const onToolbarChange = useCallback((next: DocumentToolbar | undefined) => {
    setToolbar(next);
    if (next === undefined) setShowDiff(false);
  }, []);
  const read = useQuery({
    queryFn: () => api.getArtifact(artifact.id),
    queryKey: ["artifact", artifact.id],
  });
  const document = read.data ?? artifact;
  const selectedVersion =
    version ?? versionsNewestFirst(toolbar?.versions ?? document.versions)[0]?.number;
  return (
    <section className="min-w-0 space-y-4" data-open-document={document.id}>
      <button className={`min-h-11 underline ${linkText}`} onClick={onBack} type="button">
        {DOCUMENTS_WORDS.back}
      </button>
      {read.isError ? (
        <QueryError
          error={read.error}
          message={STATE_LINES.canonical_document_refresh_failed}
          onRetry={() => void read.refetch()}
          retrying={read.isFetching}
        />
      ) : null}
      <ArtifactHeader
        artifact={document}
        highlight={false}
        isClosed={isClosed}
        onShowDiffChange={setShowDiff}
        showDiff={showDiff}
        showVersionPicker
        toolbar={document.kind === "doc" ? toolbar : undefined}
        version={version}
      >
        {document.kind === "doc" ? (
          <ArtifactDocument
            artifact={document}
            askId={askId}
            commentId={commentId}
            isClosed={isClosed}
            onToolbarChange={onToolbarChange}
            onVersionChange={onVersionChange}
            owner={owner}
            showDiff={showDiff}
            version={version}
          />
        ) : (
          <ArtifactBlobView artifact={document} version={version} />
        )}
      </ArtifactHeader>
      {document.kind !== "doc" || selectedVersion === undefined ? null : (
        <a
          className={`underline ${linkText}`}
          download=""
          href={artifactVersionUrl(document.id, selectedVersion, { download: true })}
        >
          {DOCUMENTS_WORDS.download_version} {selectedVersion}
        </a>
      )}
      <DocumentComments artifact={document} isClosed={isClosed} owner={owner} />
      <ArtifactDetails artifact={document} />
    </section>
  );
}
