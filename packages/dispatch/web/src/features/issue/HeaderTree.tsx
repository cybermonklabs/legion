import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { linkHoverText, textMutedOnSurface, textPrimaryOnSurface } from "../../theme/classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath, buildProjectPath } from "../refs/routes";

/**
 * The header's tree, its first line (dispatch://INFRA-6758; the design's Part 2, 11.1 row 1):
 * the project, then the parent with its title, then the issue's key and the control that copies
 * it. Each part above the issue is the way back up to it. The parent's title is read from the
 * parent's own issue read, the read its page makes, so opening it costs no second read; until it
 * lands the parent shows by its key alone.
 */
export function HeaderTree({ issue }: { issue: IssueDetails }): ReactNode {
  const parent = useQuery({
    ...issueQuery(issue.parent ?? undefined),
    enabled: issue.parent !== null,
  });
  return (
    <nav
      aria-label="Tree"
      className={`flex min-w-0 flex-1 basis-64 flex-wrap items-center gap-x-1.5 gap-y-1 text-xs leading-4 ${textMutedOnSurface}`}
      data-header-tree=""
    >
      <Link
        className={`shrink-0 hover:underline ${linkHoverText}`}
        to={buildProjectPath({ kind: "project", project: issue.project })}
      >
        {issue.project}
      </Link>
      <span aria-hidden="true">›</span>
      {issue.parent === null ? null : (
        <>
          <Link
            className={`min-w-0 [overflow-wrap:anywhere] hover:underline ${linkHoverText}`}
            title={parent.data?.title}
            to={buildIssuePath({ key: issue.parent, kind: "issue" })}
          >
            <span className="whitespace-nowrap">{issue.parent}</span>
            {parent.data === undefined ? null : (
              <span className={textPrimaryOnSurface}> {parent.data.title}</span>
            )}
          </Link>
          <span aria-hidden="true">›</span>
        </>
      )}
      <span className={`shrink-0 font-semibold ${textPrimaryOnSurface}`}>{issue.key}</span>
      <CopyRefButton
        className="size-6 min-h-6! min-w-6!"
        primary={{ label: `issue key ${issue.key}`, value: issue.key }}
        route={{ key: issue.key, kind: "issue" }}
      />
    </nav>
  );
}
