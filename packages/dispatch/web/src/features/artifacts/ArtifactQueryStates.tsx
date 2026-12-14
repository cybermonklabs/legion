import type { QueryKey, UseQueryResult } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { ApiError, isArtifactDeleted } from "../../api/client";
import { drawsLoading } from "../../api/read-failure";
import { useReadRetry } from "../../api/read-retry";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";

/** The part of an artifact query its page's loading and failure states read. */
type ArtifactQueryState = Pick<
  UseQueryResult<unknown>,
  "data" | "error" | "errorUpdateCount" | "isFetching" | "isPending" | "refetch"
>;

export interface ArtifactQueryStatesProps {
  query: ArtifactQueryState;
  /** The query's key, whose fetch out a press of Retry joins (`useReadRetry`). */
  queryKey: QueryKey;
  /** Shown while the artifact loads, e.g. `Loading document…`. */
  loadingLabel: string;
  /** The heading when the server answers 404, e.g. `Document not found`. */
  notFoundLabel: string;
  /** Where the not-found state's link leads: the list the artifact would have been in. */
  notFoundTo: string;
  notFoundLinkText: string;
  /** Any other failure's message, offered with a Retry. */
  errorMessage: string;
  /** What the page shows where the server answers that the document was deleted
   *  (`410 ARTIFACT_DELETED`): its deleted page (`DeletedDocumentRoute`). A page of an artifact
   *  that is never deleted - a file of an agent's conversation - passes none, and shows that
   *  answer as any other failure. */
  deleted?: ReactNode;
}

/** The heading a page of an artifact draws where Dispatch holds none at its address, with the way
 *  back to the list the artifact would have been in. */
export function ArtifactNotFound({
  label,
  linkText: text,
  to,
}: {
  readonly label: string;
  readonly linkText: string;
  readonly to: string;
}): ReactNode {
  return (
    <section>
      <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>{label}</h1>
      <Link
        className={`mt-4 inline-flex min-h-11 items-center text-sm font-medium underline ${linkText} ${linkHoverText}`}
        to={to}
      >
        {text}
      </Link>
    </section>
  );
}

/**
 * What an artifact's page shows in place of the artifact while its query is pending or has
 * failed: a loading line, a not-found heading with a way back when the server answers 404, the
 * deleted page when it answers that the document was deleted, which no read retries
 * (`isRetryableQueryError`), and any other failure with a Retry. The page renders it only in those
 * two states; past them its query holds the artifact. A failed read keeps its failure while it is
 * read again (`standsFailed`), so an automatic refetch waiting to start draws no loading line.
 */
export function ArtifactQueryStates({
  query,
  queryKey,
  loadingLabel,
  notFoundLabel,
  notFoundTo,
  notFoundLinkText,
  errorMessage,
  deleted,
}: ArtifactQueryStatesProps): ReactNode {
  const retry = useReadRetry(query, queryKey);
  if (drawsLoading(query)) {
    return <p className={textMutedOnCanvas}>{loadingLabel}</p>;
  }
  if (retry.error instanceof ApiError && retry.error.status === 404) {
    return <ArtifactNotFound label={notFoundLabel} linkText={notFoundLinkText} to={notFoundTo} />;
  }
  if (deleted !== undefined && isArtifactDeleted(retry.error)) {
    return deleted;
  }
  return <QueryError message={errorMessage} onRetry={() => void retry.retry()} />;
}
