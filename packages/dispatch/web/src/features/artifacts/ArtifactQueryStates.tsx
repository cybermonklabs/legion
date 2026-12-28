import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { ApiError, isArtifactDeleted } from "../../api/client";
import type { PageRead } from "../../api/page-error";
import { PageError, useErrorControl } from "../../components/PageError";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";

export interface ArtifactQueryStatesProps {
  query: PageRead;
  loadingLabel: string;
  notFoundLabel: string;
  notFoundTo: string;
  notFoundLinkText: string;
  notFoundBeside?: ReactNode;
  errorMessage: string;
  deleted?: ReactNode;
}

export function ArtifactNotFound({
  children,
  label,
  linkText: text,
  reads,
  to,
}: {
  readonly children?: ReactNode;
  readonly label: string;
  readonly linkText: string;
  readonly reads: readonly PageRead[];
  readonly to: string;
}): ReactNode {
  const control = useErrorControl(reads);
  return (
    <section className="space-y-4">
      <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>{label}</h1>
      <Link
        className={`inline-flex min-h-11 items-center text-sm font-medium underline ${linkText} ${linkHoverText}`}
        ref={control}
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
  notFoundLabel,
  notFoundTo,
  notFoundLinkText,
  notFoundBeside,
  errorMessage,
  deleted,
}: ArtifactQueryStatesProps): ReactNode {
  if (query.kind === "loading") {
    return <p className={textMutedOnCanvas}>{loadingLabel}</p>;
  }
  if (query.error instanceof ApiError && query.error.status === 404) {
    return (
      <ArtifactNotFound
        label={notFoundLabel}
        linkText={notFoundLinkText}
        reads={[query]}
        to={notFoundTo}
      >
        {notFoundBeside}
      </ArtifactNotFound>
    );
  }
  if (deleted !== undefined && isArtifactDeleted(query.error)) {
    return deleted;
  }
  return <PageError message={errorMessage} reads={[query]} />;
}
