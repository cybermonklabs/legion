import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import { pageHeaderControl } from "../../theme/classes";
import { linkHoverText, pageInkText, pageQuietText } from "../../theme/shell-classes";
import { foldAncestors, foldedAncestorsLabel, useHeaderAncestors } from "../issue/header-ancestors";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { type IssueAction, IssueActionsMenu } from "./IssueActionsMenu";
import { authorText, pageChrome } from "./page-structure";

/**
 * Row one of the header, in this order: the breadcrumb - the project, then the issue's
 * ancestors, the parent of them with its title, each as the way back up to it, the ones between
 * the root and the parent folded into "… N more" deeper than three levels - then the issue's
 * key and the control that copies it. At its
 * right end: Pin, Close issue and the "⋯" menu, which holds Set the parent and the acts a
 * reader needs rarely (the design's Part 2, 11.1 rows 1 and 9). Below the phone's width the row
 * starts with the control that opens the navigation, three strokes drawn as a shape, where the
 * shell draws no rail (the 390 px picture). Nothing opens a Details panel: every property
 * stands in the sidebar (the design's 11.2).
 *
 * It is the prototype's `.row1` and `.crumb`: the crumbs in the quiet grey, the key in the ink.
 */
export function IssueIdentityRow({
  actions,
  controls,
  issueKey,
  onActionsOpen,
  parent,
  project,
}: {
  actions: readonly IssueAction[];
  /** The header's own controls at the right of the tree, before the "⋯": Pin and Close issue. */
  controls: ReactNode;
  issueKey: string;
  /** Told as a press opens the "⋯" (`IssueActionsMenu`'s `onOpen`). */
  onActionsOpen?: () => void;
  parent: string | null;
  project: string;
}): ReactNode {
  const [chainOpen, setChainOpen] = useState(false);
  const chain = useHeaderAncestors(issueKey, parent);
  const { drawn, folded } = foldAncestors(chain, chainOpen);
  return (
    // From 768 px up the row wraps rather than cutting a key: at 320 px of that layout the
    // controls take a second line, and nothing on the row is ever drawn short. Below 768 px it
    // does not wrap: the row's own acts - Pin, Close issue and the "⋯" - stay beside the tree,
    // where the design draws them on a phone (11.1 row 9, and the 390 px picture of 18.1), and
    // the tree gives way instead, wrapping inside itself. Drawn as words those three took more
    // room than 390 px holds and fell onto a row of their own under the tree, with the tree's
    // own parts over three more (step 9's review, fix 7). Below 768 px, where a control is
    // 36 px tall and its touch target 44 px (the design's 15.1), the lines of a wrapped tree
    // stand 8 px apart, so that two targets never overlap and a press beside a control reaches
    // that control (Part 5, 22.3's hit targets).
    <div
      className="flex min-h-[22px] min-w-0 flex-wrap items-center gap-x-2 gap-y-1 max-md:flex-nowrap max-md:gap-y-2"
      data-testid="issue-identity"
    >
      <ShellNavigationButton className={pageHeaderControl} />
      <div
        className={`flex min-w-0 flex-wrap items-center gap-2 text-xs leading-[18px] font-medium max-md:flex-auto ${pageQuietText}`}
      >
        {/* The project and the "›" after it are the two parts of the tree the phone's picture
            draws none of: it begins at the parent (18.1's 390 px pictures draw
            "INFRA-222 › INFRA-481" and "… › AHXV6-19 › AHXV6-1393"), and the navigation this
            row opens reaches the project's own page. */}
        <span className="min-w-0 [overflow-wrap:anywhere] max-md:hidden" {...authorText}>
          {project}
        </span>
        <span aria-hidden="true" className="shrink-0 max-md:hidden" {...pageChrome}>
          ›
        </span>
        {drawn.map((ancestor, index) => (
          <span className="flex min-w-0 flex-wrap items-center gap-2" key={ancestor.key}>
            {/* No `dispatch-inline-link`: that class is for a link inside a sentence's line box,
                and this link is a flex item of row one, where the class's 6 px of padding below
                1280 px makes the row 30 px tall and the band 69 px, not the 63 px the band is
                held to. Where a pointer of the device is coarse, the header's rule in
                `styles.css` takes the 44 px floor off the link. */}
            <Link
              className={`min-w-0 underline underline-offset-2 [overflow-wrap:anywhere] ${linkHoverText}`}
              to={buildIssuePath({ key: ancestor.key, kind: "issue" })}
              {...authorText}
            >
              {ancestor.key}
              {/* The parent shows its title; the ancestors above it are their keys. The title
                  is cut with an ellipsis: a 200-character parent title laid out whole made row
                  one's crumb the widest thing on the row, and the row wrapped, which put "⋯" on
                  a line of its own above the title
                  (dispatch://INFRA-6758/comment/b33d8bfe-1490-4b89-ae77-d958102e50c8, fault 4).
                  The cut holds the crumb to a width the row has room for at 1024 px, so Pin,
                  Close issue and "⋯" keep the breadcrumb's line; nothing else on the row is
                  ever drawn short, the key and the project included.

                  The cut is the CSS one, so the whole title stays in the link's text and in its
                  accessible name, and the link opens the parent's page: no element of this page
                  carries a tooltip (root R6, "no element of the page, outside the application's
                  shell, carries a tooltip"), so the whole title is said there and not in a
                  `title` (the INFRA-6758 architect, 2026-12-03,
                  dispatch://INFRA-6758/comment/b2241d92-8d4a-4d19-aa96-4bb091dd9f03). */}
              {/* At 760 px and below the title is said in the link's name and drawn nowhere
                  (`sr-only`): the picture of the design's 18.1 draws the tree there as the
                  parent's key, the issue's key and the copy control, with Pin, "Close issue"
                  and the "⋯" at its right on the same line (11.1 row 9). Drawn, even cut to
                  288 px, it took the row's width and pushed those three onto a line of their
                  own, which made the header 238 px around the title against the 220 px the
                  picture draws. */}
              {ancestor.title === undefined || index !== drawn.length - 1 ? null : (
                <>
                  {" "}
                  <span
                    className={`inline-block max-w-72 truncate align-bottom max-md:sr-only ${pageInkText}`}
                    data-breadcrumb-title=""
                  >
                    {ancestor.title}
                  </span>
                </>
              )}
            </Link>
            <span aria-hidden="true" className="shrink-0" {...pageChrome}>
              ›
            </span>
            {index !== 0 || folded === 0 ? null : (
              <>
                <button
                  className={`${pageHeaderControl} shrink-0`}
                  onClick={() => setChainOpen(true)}
                  type="button"
                  {...pageChrome}
                >
                  {foldedAncestorsLabel(folded)}
                </button>
                <span aria-hidden="true" className="shrink-0" {...pageChrome}>
                  ›
                </span>
              </>
            )}
          </span>
        ))}
        <span className={`shrink-0 font-semibold ${pageInkText}`} {...authorText}>
          {issueKey}
        </span>
        {/* The design language's control height at each width (Part 3, 15.1), as row one's
            other controls are, so the row keeps one height. `!` wins over the shared control's
            own floors, 44 px and 32 px from `md`; `ds-control` gives the 36 px box back the
            44 px press square a finger is owed, which the floors it overrides carried (Part 5,
            22.3, read by the hit-target audit of `e2e/header-ask-card.e2e.ts`). */}
        <CopyRefButton
          className="ds-control size-7 min-h-7! min-w-7! max-md:size-9 max-md:min-h-9! max-md:min-w-9!"
          primary={{ label: `issue key ${issueKey}`, value: issueKey }}
          route={{ key: issueKey, kind: "issue" }}
        />
      </div>
      {/* What holds the acts at the row's right end from 768 px up. Below it the tree takes
          that room itself (`max-md:flex-auto`), so this takes none of it. */}
      <span className="flex-1 max-md:hidden" />
      {/* The header's own acts, at the right of the tree (the design's 11.1 row 9): Pin and
          Close issue, then the "⋯" with the acts a reader needs rarely. */}
      {controls}
      <IssueActionsMenu actions={actions} onOpen={onActionsOpen} />
    </div>
  );
}
