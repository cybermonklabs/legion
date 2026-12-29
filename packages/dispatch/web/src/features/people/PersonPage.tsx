import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { api, apiErrorMessage } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { nextOffsetPage } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { LabelPill } from "../../components/Pill";
import { RefreshFailed } from "../../components/RefreshFailed";
import { nextPageRead, retryPages } from "../../components/read-button";
import { ShowMore } from "../../components/ShowMore";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { parseIssuePath, unknownToShell } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { EMPTY_CUT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { useDocumentTitle } from "../shell/useDocumentTitle";

const PAGE_SIZE = 50;

const RELATION_LABELS: Record<string, string> = {
  authored_by: "Authored",
  delivered_to: "Received",
};

export function PersonPage(): ReactNode {
  const { login = "" } = useParams();
  const queryClient = useQueryClient();
  useDocumentTitle(`${login} · Dispatch`);
  const nodes = useInfiniteQuery({
    getNextPageParam: nextOffsetPage,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => api.listPersonNodes(login, { limit: PAGE_SIZE, offset: pageParam }),
    queryKey: ["people", login, "nodes"],
  });

  const read = usePageRead(["people", login, "nodes"], {
    data: nodes.data,
    error: nodes.error,
    fetchStatus: nodes.fetchStatus,
    refetch: retryPages(nodes, queryClient, ["people", login, "nodes"]),
  });
  if (read.replaced) {
    return (
      <PageError
        message={`Could not load this page: ${apiErrorMessage(read.error, "network error")}`}
        reads={[read]}
      />
    );
  }
  if (nodes.data === undefined) return <LoadingSkeleton label="Loading this person's nodes" />;
  const rows = nodes.data.pages.flatMap((page) => page.rows ?? []);

  return (
    <section aria-label="Person">
      <RefreshFailed reads={[read]} what="this page" />
      <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
        <Link className={`text-sm ${linkText} ${linkHoverText}`} to="/">
          ← Inbox
        </Link>
        <h1 className={`mt-1 text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          {nodes.data.pages[0]?.person ?? login}
        </h1>
        <p className={`mt-1 text-sm ${textMutedOnCanvas}`}>
          What this person wrote and what reached them, newest first.
        </p>
      </header>
      {rows.length === 0 ? (
        <EmptyState
          label="Person empty state"
          message="Nothing this person wrote and nothing delivered to them is recorded yet."
        />
      ) : (
        <ul aria-label="Person nodes" className="space-y-3">
          {rows.map((row) => {
            const deleted = postDeletion(row);
            return (
              <li
                className={`rounded-xl border p-3 ${card} ${borderDefault}`}
                key={`${row.kind}:${row.id}`}
              >
                <div className={`flex flex-wrap items-center gap-2 text-xs ${textMutedOnCanvas}`}>
                  <Timestamp at={row.created_at} />
                  <span>
                    {row.kind}
                    <EditedMark at={row.edited_at} deleted={deleted} />
                  </span>
                  {(row.relations ?? []).map((relation) => (
                    <LabelPill key={relation}>{RELATION_LABELS[relation] ?? relation}</LabelPill>
                  ))}
                </div>
                <PostPreview
                  taskComments={EMPTY_CUT}
                  className="mt-2 text-sm"
                  deleted={deleted}
                  fullTitle
                  lines={2}
                  markdown={row.title}
                  source={textSourceOf(
                    textSourceKind(row.kind),
                    row.id,
                    unknownToShell(row.href) ? undefined : parseIssuePath(row.href)?.key,
                    row.question_document
                  )}
                  surface="person-node-title"
                  tree={row.title_tree}
                  wholeText={!row.title_piece}
                />
                <Link
                  className={`mt-2 inline-block min-h-11 py-2 text-sm ${linkText} ${linkHoverText}`}
                  to={row.href}
                >
                  Open
                </Link>
              </li>
            );
          })}
        </ul>
      )}
      <ShowMore
        hasMore={nodes.hasNextPage}
        onFetch={() => void nodes.fetchNextPage()}
        read={nextPageRead(nodes)}
      />
    </section>
  );
}
