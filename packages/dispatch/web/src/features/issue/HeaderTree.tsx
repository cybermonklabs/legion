import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { textPrimaryOnSurface } from "../../theme/classes";
import { linkHoverText, textMutedOnSurface } from "../../theme/shell-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";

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
    // One line, as the design draws it (Part 2, 11.1 row 1; Part 5, 21.2 rule 5): the project and
    // the issue's key keep their room, and the parent's title gives way, cut after it runs out of
    // room, its whole key and title its tooltip.
    <nav
      aria-label="Tree"
      className={`flex min-w-0 flex-1 basis-64 items-center gap-x-2 text-xs leading-4 ${textMutedOnSurface}`}
      data-header-tree=""
    >
      <Link
        className={`shrink-0 hover:underline ${linkHoverText}`}
        to={buildProjectPath({ kind: "project", project: issue.project })}
      >
        {issue.project}
      </Link>
      <span aria-hidden="true" className="shrink-0">
        ›
      </span>
      {issue.parent === null ? null : (
        <>
          <Link
            className={`min-w-0 truncate hover:underline ${linkHoverText}`}
            title={
              parent.data === undefined ? issue.parent : `${issue.parent} ${parent.data.title}`
            }
            to={buildIssuePath({ key: issue.parent, kind: "issue" })}
          >
            {issue.parent}
            {parent.data === undefined ? null : (
              <span className={textPrimaryOnSurface}> {parent.data.title}</span>
            )}
          </Link>
          <span aria-hidden="true" className="shrink-0">
            ›
          </span>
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
