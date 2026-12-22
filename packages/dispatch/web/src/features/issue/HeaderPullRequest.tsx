import type { ReactNode } from "react";

import type { ExternalLink, IssueDetails } from "../../api/types";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { GitHubLink, isPullRequestLink } from "./GitHubLink";
import { CODE_GROUP_ID } from "./IssueSidebar";

/** A GitHub pull request link's number, read from its address (`/pull/<n>`), or 0. */
function pullNumber(link: ExternalLink): number {
  return Number(link.url.match(/\/pull\/(\d+)/)?.[1] ?? 0);
}

/**
 * The header's one pull request (the design's Part 2, 11.1 row 5): the one Dispatch attributed
 * to the issue (`pull_request`), else the link with the highest number, with its repository and
 * number, its title, its state and its checks as the live read gives them (`GitHubLink`), and
 * "+N more" for the others, which stand one press away in the sidebar's Code group. An issue
 * with no pull request link draws nothing.
 */
export function HeaderPullRequest({
  deferDetails,
  issue,
  onRevealSidebar,
}: {
  deferDetails?: boolean;
  issue: IssueDetails;
  /** Reveals the Code group when its sidebar is folded. Otherwise the link works normally. */
  onRevealSidebar?: () => void;
}): ReactNode {
  const pullRequests = (issue.external_links ?? []).filter(isPullRequestLink);
  // The issue's own link where one names the attributed pull request: it carries the name the
  // link was stored under, which a bare `{ kind: "url" }` would drop, leaving the header to
  // draw the address itself. Only a pull request Dispatch attributed with no stored link of
  // its own falls back to the address.
  const attributed: ExternalLink | undefined =
    issue.pull_request === undefined
      ? undefined
      : (pullRequests.find((link) => link.url === issue.pull_request?.url) ?? {
          kind: "url",
          url: issue.pull_request.url,
        });
  const shown =
    attributed ??
    pullRequests.reduce<ExternalLink | undefined>(
      (best, link) => (best === undefined || pullNumber(link) > pullNumber(best) ? link : best),
      undefined
    );
  if (shown === undefined) return null;
  const more = pullRequests.filter((link) => link.url !== shown.url).length;
  // The pull request is words of the head's line, not a control: an inline link, and "+N more"
  // after it as another, in a box the line lays out, which wraps them as words (the design's
  // Part 5, 21.2 rules 3 and 5; `dispatch-inline-link`).
  return (
    <span className="min-w-0 max-w-full text-sm" data-header-pull-request="">
      <GitHubLink
        deferDetails={deferDetails}
        inline
        knownState={issue.pull_request?.url === shown.url ? issue.pull_request.state : undefined}
        link={shown}
      />
      {more === 0 ? null : (
        <>
          {" "}
          <a
            className={`dispatch-inline-link ml-1 text-xs ${linkText} ${linkHoverText}`}
            href={`#${CODE_GROUP_ID}`}
            onClick={
              onRevealSidebar === undefined
                ? undefined
                : (event) => {
                    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
                    event.preventDefault();
                    onRevealSidebar();
                  }
            }
          >
            +{more} more
          </a>
        </>
      )}
    </span>
  );
}
