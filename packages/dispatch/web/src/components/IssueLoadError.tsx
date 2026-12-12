import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { QueryError } from "./QueryError";

/** The issue pages' failed-read presentation; each page owns its failure and Retry. */
export function IssueLoadError({
  className,
  issueKey,
  notFound,
  onRetry,
}: {
  className?: string;
  issueKey: string;
  notFound: boolean;
  onRetry: () => void;
}): ReactNode {
  return (
    <section className={className}>
      <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>
        {notFound ? "Issue not found" : "Couldn't load this issue"}
      </h1>
      {notFound ? (
        <p className={`mt-2 text-sm ${textSecondaryOnCanvas}`}>
          {issueKey} doesn&apos;t exist, or you don&apos;t have access to it.
        </p>
      ) : (
        <div className="mt-2">
          <QueryError message="Couldn't load this issue." onRetry={onRetry} />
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
