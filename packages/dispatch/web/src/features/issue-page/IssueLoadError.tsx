import type { UseQueryResult } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { ApiError, isReadRefusal } from "../../api/client";
import { QueryError } from "../../components/QueryError";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";

export function hasNothingToShow(
  read: Pick<UseQueryResult, "data" | "error" | "isError">
): boolean {
  return read.isError && (read.data === undefined || isReadRefusal(read.error));
}

export function IssueLoadError({
  className,
  elementTiming,
  error,
  issueKey,
  onRetry,
  retrying,
}: {
  className?: string;
  elementTiming?: string;
  error: unknown;
  issueKey: string;
  onRetry: () => Promise<unknown>;
  retrying: boolean;
}): ReactNode {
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
          <QueryError message="Couldn't load this issue." onRetry={onRetry} retrying={retrying} />
        </div>
      )}
      <Link
        className={`mt-4 inline-block text-sm font-medium underline ${linkText} ${linkHoverText}`}
        to="/"
      >
        Back to inbox
      </Link>
    </section>
  );
}
