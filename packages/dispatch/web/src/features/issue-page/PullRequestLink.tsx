import type { IssueDetails } from "@legion/contracts";
import { CONTROL_TARGET } from "@legion/design/ui";
import type { ReactNode } from "react";
import { safeExternalHref } from "../../lib/external-href";
import { focusVisibleRing, pageInkText, pageMutedText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "./page-structure";
import { PULL_REQUEST_STATE_WORDS } from "./page-words";

export function PullRequestLink({
  pullRequest,
}: {
  pullRequest: IssueDetails["pull_request"];
}): ReactNode {
  if (pullRequest === undefined) return null;
  const href = safeExternalHref(pullRequest.url);
  if (href === null) return null;
  return (
    <a
      className={`${CONTROL_TARGET} inline-flex min-h-6 shrink-0 items-center gap-1 text-xs font-medium underline ${pageInkText} ${focusVisibleRing}`}
      data-testid="issue-pull-request"
      href={href}
      rel="noreferrer"
      target="_blank"
      {...pageChrome}
    >
      <span {...authorText}>{`#${pullRequest.number}`}</span>{" "}
      <span className={`font-normal ${pageMutedText}`}>
        {PULL_REQUEST_STATE_WORDS[pullRequest.state]}
      </span>
    </a>
  );
}
