import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { ApiError, isOlderBuild } from "../../api/client";
import { QueryError } from "../../components/QueryError";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";

/**
 * What an issue's page draws in its own place when the read of the issue failed: that the issue
 * is not found, where Dispatch said so, else that it could not be loaded, with a Retry. The
 * `404` the client builds once its no-route retries are spent says that a new release is in
 * progress and nothing of the issue (`isOlderBuild`), so it is not the `404` of an issue that is
 * missing.
 */
export function IssueReadFailure({
  className,
  error,
  issueKey,
  onRetry,
}: {
  className?: string;
  error: unknown;
  issueKey: string;
  onRetry: () => void;
}): ReactNode {
  const olderBuild = isOlderBuild(error);
  const notFound = !olderBuild && error instanceof ApiError && error.status === 404;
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
          <QueryError
            message={olderBuild ? NO_ROUTE_ROLLING_RELEASE_MESSAGE : "Couldn't load this issue."}
            onRetry={onRetry}
          />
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
