import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { ApiError } from "../../api/client";
import type { PageRead } from "../../api/page-error";
import { useErrorControl } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";

export function IssueLoadError({
  className,
  elementTiming,
  error,
  issueKey,
  reads,
}: {
  className?: string;
  elementTiming?: string;
  error: unknown;
  issueKey: string;
  reads: readonly PageRead[];
}): ReactNode {
  const control = useErrorControl(reads);
  const replaced = reads.filter((read) => read.replaced);
  const notFound = error instanceof ApiError && error.status === 404;
  return (
    <section className={className}>
      <h1
        className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
        {...{ elementtiming: elementTiming }}
      >
        {notFound ? "Issue not found" : "Couldn't load this issue"}
      </h1>
      {notFound ? (
        <p className={`mt-2 text-sm ${textSecondaryOnCanvas}`}>
          {issueKey} doesn&apos;t exist, or you don&apos;t have access to it.
        </p>
      ) : (
        <div className="mt-2">
          <QueryError
            message="Couldn't load this issue."
            onRetry={() => {
              for (const read of replaced) void read.refetch();
            }}
            reads={replaced}
          />
        </div>
      )}
      <Link
        className={`mt-4 inline-block text-sm font-medium underline ${linkText} ${linkHoverText}`}
        data-error-link=""
        ref={control}
        to="/"
      >
        Back to inbox
      </Link>
    </section>
  );
}
