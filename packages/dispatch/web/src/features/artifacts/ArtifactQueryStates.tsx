import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";

interface ArtifactQueryState {
  error: unknown;
  isFetching: boolean;
  isPending: boolean;
  refetch: () => Promise<unknown>;
}

export interface ArtifactQueryStatesProps {
  query: ArtifactQueryState;
  loadingLabel: string;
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
  query,
  loadingLabel,
  errorMessage,
}: ArtifactQueryStatesProps): ReactNode {
  if (query.isPending) {
    return <p className={textMutedOnCanvas}>{loadingLabel}</p>;
  }
  return (
    <QueryError
      error={query.error}
      message={errorMessage}
      onRetry={() => query.refetch()}
      retrying={query.isFetching}
    />
  );
}
