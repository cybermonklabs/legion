import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { useTooltips } from "../../components/tooltips";
import { textPrimaryOnSurface } from "../../theme/classes";
import { linkHoverText, textMutedOnSurface } from "../../theme/shell-classes";
import { chipWords } from "../issue-page/node-row-chip";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { foldAncestors, foldedAncestorsLabel, useHeaderAncestors } from "./header-ancestors";

const CRUMB_TITLE_LIMIT = 40;

/**
 * The header's tree, its first line (the design's Part 2, 11.1 row 1):
 * the project, then the issue's ancestors, then its key and the control that copies it. Each
 * part above the issue is the way back up to it. Deeper than three levels the ancestors between
 * the root and the parent fold into "… N more", which opens the whole chain. Each ancestor's
 * title is read from its own issue read, the read its page makes, so opening it costs no second
 * read; until the walk lands the parent shows by its key alone.
 */
export function HeaderTree({ issue }: { issue: IssueDetails }): ReactNode {
  const [chainOpen, setChainOpen] = useState(false);
  const tooltips = useTooltips();
  const chain = useHeaderAncestors(issue.key, issue.parent);
  const { drawn, folded } = foldAncestors(chain, chainOpen);
  return (
    // One line, as the design draws it (Part 2, 11.1 row 1; Part 5, 21.2 rule 5): the project and
    // the issue's key keep their room, and the parent's title gives way, cut after it runs out of
    // room, its whole key and title its tooltip.
    //
    // Below 768 px the tree asks for no width of its own (`md:basis-64`), so the header's own
    // acts keep its line rather than wrapping under it, and it draws neither the project nor the
    // parent's title, as the design's 390 px pictures draw it: the parent's key, the issue's key
    // and the copy control (18.1; step 9's review, fix 7). The title stays in the link's name,
    // after the key and a space.
    <nav
      aria-label="Tree"
      className={`flex min-w-0 flex-1 items-center gap-x-2 text-xs leading-4 md:basis-64 ${textMutedOnSurface}`}
      data-header-tree=""
    >
      {/* The project's and the parent's links are words of the tree's line, not controls: each
          is an inline link in a box of its own (`dispatch-inline-link`), which the line lays out
          and, for the parent, cuts after it runs out of room (the design's Part 5, 21.2 rule 3).
          The project's box is hidden below 768 px, with the "›" after it. */}
      <span className="shrink-0 max-md:hidden">
        <Link
          className={`dispatch-inline-link hover:underline ${linkHoverText}`}
          to={buildProjectPath({ kind: "project", project: issue.project })}
        >
          {issue.project}
        </Link>
      </span>
      <span aria-hidden="true" className="shrink-0 max-md:hidden">
        ›
      </span>
      {drawn.map((ancestor, index) => (
        <span className="flex min-w-0 items-center gap-x-2" key={ancestor.key}>
          {/* Below 768 px the ancestor keeps its whole key (`max-md:shrink-0`): the key gave way
              there and the issue's own key was drawn over its parent's cut key
              (`header-481-today-390x844-whole-1.png`). The title it would draw is said in the
              link's name alone at that width, so the key is all the link takes. */}
          <span className="min-w-0 truncate max-md:shrink-0" data-header-ancestor="">
            <Link
              className={`dispatch-inline-link hover:underline ${linkHoverText}`}
              aria-label={ancestor.title === undefined ? ancestor.key : `${ancestor.key} ${ancestor.title}`}
              title={tooltips && ancestor.title !== undefined ? `${ancestor.key} ${ancestor.title}` : undefined}
              to={buildIssuePath({ key: ancestor.key, kind: "issue" })}
            >
              {ancestor.key}
              {/* Only the parent shows its title; the ancestors above it are their keys. */}
              {ancestor.title === undefined || index !== drawn.length - 1 ? null : (
                <>
                  {" "}
                  <span
                    aria-hidden="true"
                    className={`max-md:hidden ${textPrimaryOnSurface}`}
                    data-breadcrumb-title=""
                  >
                    {chipWords(ancestor.title, CRUMB_TITLE_LIMIT)}
                  </span>
                </>
              )}
            </Link>
          </span>
          <span aria-hidden="true" className="shrink-0">
            ›
          </span>
          {index !== 0 || folded === 0 ? null : (
            <>
              <button
                className={`ds-control inline-flex h-7 shrink-0 items-center rounded-md px-1 outline-none hover:underline focus-visible:ring-2 max-md:h-9 ${linkHoverText}`}
                onClick={() => setChainOpen(true)}
                type="button"
              >
                {foldedAncestorsLabel(folded)}
              </button>
              <span aria-hidden="true" className="shrink-0">
                ›
              </span>
            </>
          )}
        </span>
      ))}
      <span className={`shrink-0 font-semibold ${textPrimaryOnSurface}`}>{issue.key}</span>
      {/* `ds-control` gives the 36 px box the 44 px press square a finger is owed, which the
          floors the sizes below override carried (the design's Part 5, 22.3, read by the
          hit-target audit of `e2e/header-ask-card.e2e.ts`). */}
      <CopyRefButton
        className="ds-control size-7 min-h-7! min-w-7! max-md:size-9 max-md:min-h-9! max-md:min-w-9!"
        primary={{ label: `issue key ${issue.key}`, value: issue.key }}
        route={{ key: issue.key, kind: "issue" }}
      />
    </nav>
  );
}
