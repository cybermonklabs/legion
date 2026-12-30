import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { ApiError } from "../../api/client";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";

interface ArtifactQueryState {
  error: unknown;
  isFetching: boolean;
  isPending: boolean;
  refetch: () => unknown;
}

export interface ArtifactQueryStatesProps {
  children?: ReactNode;
  query: ArtifactQueryState;
  loadingLabel: string;
  notFoundLabel: string;
  notFoundTo: string;
  notFoundLinkText: string;
  errorMessage: string;
}

export function ArtifactNotFound({
  children,
  label,
  linkText: text,
  to,
}: {
  readonly children?: ReactNode;
  readonly label: string;
  readonly linkText: string;
  readonly to: string;
}): ReactNode {
  return (
    <section className="space-y-4">
      <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>{label}</h1>
      <Link
        className={`inline-flex min-h-11 items-center text-sm font-medium underline ${linkText} ${linkHoverText}`}
        to={to}
      >
        {text}
      </Link>
      {children}
    </section>
  );
}

export function ArtifactQueryStates({
  children,
  query,
  loadingLabel,
  notFoundLabel,
  notFoundTo,
  notFoundLinkText,
  errorMessage,
}: ArtifactQueryStatesProps): ReactNode {
  if (query.isPending) {
    return <p className={textMutedOnCanvas}>{loadingLabel}</p>;
  }
  if (query.error instanceof ApiError && query.error.status === 404) {
    return (
      <ArtifactNotFound label={notFoundLabel} linkText={notFoundLinkText} to={notFoundTo}>
        {children}
      </ArtifactNotFound>
    );
  }
  return (
    <QueryError
      message={errorMessage}
      onRetry={() => void query.refetch()}
      retrying={query.isFetching}
    />
  );
}
