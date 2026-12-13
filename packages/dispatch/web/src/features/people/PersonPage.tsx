import { Row, RowActions, RowGrid, RowMetadata, RowState, RowWords } from "@legion/design";
import { EmptyState } from "@legion/design/components/EmptyState";
import { LabelPill } from "@legion/design/components/Pill";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "@legion/design/theme/shell-classes";
import { useInfiniteQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../../api/client";
import { nextOffsetPage } from "../../api/queries";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { ShowMore } from "../../components/ShowMore";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { parseIssuePath, unknownToShell } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { Timestamp } from "../refs/Timestamp";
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
  const nodes = useInfiniteQuery({
    getNextPageParam: nextOffsetPage,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => api.listPersonNodes(login, { limit: PAGE_SIZE, offset: pageParam }),
    queryKey: ["people", login, "nodes"],
  });

  if (nodes.isPending) return <LoadingSkeleton label="Loading this person's nodes" />;
  if (nodes.isError) {
    return <p className={dangerText}>Could not load this page: {nodes.error.message}</p>;
  }
  const rows = nodes.data.pages.flatMap((page) => page.rows ?? []);

  return (
    <section aria-label="Person">
      <header className={`mb-6 border-b pb-4 ${borderDefault}`}>
        <Link className={`type-body ${linkText} ${linkHoverText}`} to="/">
          ← Inbox
        </Link>
        <h1 className={`mt-1 type-title tracking-tight ${textPrimaryOnCanvas}`}>
          {nodes.data.pages[0]?.person ?? login}
        </h1>
        <p className={`mt-1 type-body ${textMutedOnCanvas}`}>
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
                className={`rounded-card border p-3 ${card} ${borderDefault}`}
                key={`${row.kind}:${row.id}`}
              >
                <Row>
                  <RowGrid>
                    <RowMetadata className={`type-meta ${textMutedOnCanvas}`}>
                      <Timestamp at={row.created_at} ownStop />
                      <span>
                        {row.kind}
                        <EditedMark at={row.edited_at} deleted={deleted} />
                      </span>
                    </RowMetadata>
                    <RowState>
                      {(row.relations ?? []).map((relation) => (
                        <LabelPill key={relation}>
                          {RELATION_LABELS[relation] ?? relation}
                        </LabelPill>
                      ))}
                    </RowState>
                    <RowWords>
                      <PostPreview
                        className="mt-2 type-body"
                        deleted={deleted}
                        fullTitle
                        lines={2}
                        markdown={row.title}
                        source={textSourceOf(
                          textSourceKind(row.kind),
                          row.id,
                          // A person's list has no issue of its own; only the row's target can
                          // supply the issue that resolves a role in its words.
                          unknownToShell(row.href) ? undefined : parseIssuePath(row.href)?.key
                        )}
                        surface="person-node-title"
                        tree={row.title_tree}
                      />
                    </RowWords>
                    <RowActions>
                      <Link
                        className={`mt-2 inline-block min-h-11 py-2 type-body ${linkText} ${linkHoverText}`}
                        to={row.href}
                      >
                        Open
                      </Link>
                    </RowActions>
                  </RowGrid>
                </Row>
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
