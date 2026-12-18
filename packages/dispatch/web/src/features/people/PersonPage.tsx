import { useInfiniteQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { nextOffsetPage } from "../../api/queries";
import { standsFailed } from "../../api/read-failure";
import { readerOf } from "../../api/read-purpose";
import { useKeptReadError } from "../../api/read-retry";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { LabelPill } from "../../components/Pill";
import { ShowMore } from "../../components/ShowMore";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { parseIssuePath, unknownToShell } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { Timestamp } from "../refs/Timestamp";
import { EMPTY_CUT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { useDocumentTitle } from "../shell/useDocumentTitle";

const PAGE_SIZE = 50;

/** What each tie reads as on the page. A row carries one or both: a comment a person wrote that
 *  was then delivered back to a session of theirs is authored and received at once. */
const RELATION_LABELS: Record<string, string> = {
  authored_by: "Authored",
  delivered_to: "Received",
};

/** `/people/<login>`: one person's page, from one `GET /api/v1/people/{login}/nodes` — what they
 *  wrote and what reached them, newest first, read from the node and tuple store. Every row is
 *  re-read from that route: the page holds no list of its own and walks no edge, because the
 *  route takes no kind, filter or traversal. A comment its author deleted keeps its row, drawn
 *  as the deleted line in place of its title (`DeletedBody`), and one its author edited says
 *  ` · edited` after its kind in the row's byline (`EditedMark`), as every surface that prints a
 *  post marks it (dispatch://INFRA-1523, R2 and R3). A row with neither mark draws exactly what
 *  it drew before the marks. */
export function PersonPage(): ReactNode {
  const { login = "" } = useParams();
  useDocumentTitle(`${login} · Dispatch`);
  const nodesKey = ["people", login, "nodes"];
  const nodes = useInfiniteQuery({
    getNextPageParam: nextOffsetPage,
    initialPageParam: 0,
    queryFn: (context) =>
      readerOf(context).listPersonNodes(login, { limit: PAGE_SIZE, offset: context.pageParam }),
    queryKey: nodesKey,
  });
  const error = useKeptReadError(nodes, nodesKey);

  if (nodes.isError || standsFailed(nodes)) {
    return (
      <p className={dangerText}>Could not load this page: {error?.message ?? "network error"}</p>
    );
  }
  if (nodes.isPending) return <LoadingSkeleton label="Loading this person's nodes" />;
  const rows = nodes.data.pages.flatMap((page) => page.rows ?? []);

  return (
    <section aria-label="Person">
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
                  // api/person_nodes.go reads refs.FirstLineWithin, not the stored text whole.
                  taskComments={EMPTY_CUT}
                  className="mt-2 text-sm"
                  deleted={deleted}
                  fullTitle
                  lines={2}
                  markdown={row.title}
                  source={textSourceOf(
                    textSourceKind(row.kind),
                    row.id,
                    // The row carries no issue key; a comment on an issue links to that issue's
                    // conversation, so a role reference in its line is read by that issue.
                    // An address of the new issue page alone, which no row's link is, names no
                    // issue here, as on `main` (`unknownToShell`).
                    unknownToShell(row.href) ? undefined : parseIssuePath(row.href)?.key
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
        fetching={nodes.isFetchingNextPage}
        hasMore={nodes.hasNextPage}
        onFetch={() => void nodes.fetchNextPage()}
      />
    </section>
  );
}
