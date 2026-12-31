import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { PageRead } from "../../api/page-error";
import { PageError, useErrorControl } from "../../components/PageError";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";

export interface ArtifactQueryStatesProps {
  query: PageRead;
  loadingLabel: string;
  errorMessage: string;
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
  errorMessage,
}: ArtifactQueryStatesProps): ReactNode {
  if (query.kind === "loading") {
    return <p className={textMutedOnCanvas}>{loadingLabel}</p>;
  }
  return <PageError message={errorMessage} reads={[query]} />;
}
