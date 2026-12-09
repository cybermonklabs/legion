import type { ReactNode } from "react";

import type { IssueDetails } from "../../api/types";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { GitHubLink, isPullRequestLink, primaryPullRequest } from "./GitHubLink";
import { CODE_GROUP_ID } from "./IssueSidebar";

/**
 * The header's one pull request (the design's Part 2, 11.1 row 5): the one Dispatch attributed
 * to the issue (`pull_request`), else the link with the highest number, with its repository and
 * number, its title, its state and its checks as the live read gives them (`GitHubLink`), and
 * "+N more" for the others, which stand one press away in the sidebar's Code group. An issue
 * with no pull request link draws nothing.
 *
 * Both issue pages draw this one node, so the header reads the same pull request on each.
 */
export function HeaderPullRequest({ issue }: { issue: IssueDetails }): ReactNode {
  const shown = primaryPullRequest(issue);
  if (shown === undefined) return null;
  const more = (issue.external_links ?? []).reduce(
    (count, link) => count + (link.url !== shown.url && isPullRequestLink(link) ? 1 : 0),
    0
  );
  return (
    <span className="flex min-w-0 max-w-full items-center gap-2" data-header-pull-request="">
      <GitHubLink link={shown} />
      {more === 0 ? null : (
        <a className={`shrink-0 text-xs ${linkText} ${linkHoverText}`} href={`#${CODE_GROUP_ID}`}>
          +{more} more
        </a>
      )}
    </span>
  );
}
