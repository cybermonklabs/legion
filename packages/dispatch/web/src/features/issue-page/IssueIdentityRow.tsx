import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import { pageHeaderControl, pageRowHoverBg } from "../../theme/classes";
import { linkHoverText, pageInkText, pageQuietText } from "../../theme/shell-classes";
import { foldAncestors, foldedAncestorsLabel, useHeaderAncestors } from "../issue/header-ancestors";
import { authorText, pageChrome } from "../issue/text-marks";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { ShellNavigationButton } from "../shell/shell-navigation";
import { ISSUE_ACTION_ROW, type IssueAction, IssueActionsMenu } from "./IssueActionsMenu";
import { WHOLE_TREE_ATTRIBUTE } from "./identity-block";
import { chipWords } from "./node-row-chip";

/** How many characters of the parent's title the breadcrumb draws, the ellipsis included: about
 *  the 288 px the crumb's title had at 12 px, which is what the row has room for at 1024 px
 *  beside Pin, Close issue and the "⋯" (`chipWords` cuts it at a word). The whole title stands
 *  in the link's accessible name whatever this is. */
export const CRUMB_TITLE_LIMIT = 40;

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
  condensed = false,
  controls,
  issueKey,
  onActionsOpen,
  parent,
  project,
}: {
  actions: readonly IssueAction[];
  /** Whether the header has scrolled away and this row is the band that stays: the band keeps
   *  the key and the title on one line (the design's 11.1, the paragraph under the table), so
   *  the project and the ancestors above the issue are left out of it. The row's own acts stay:
   *  a reader who has scrolled still pins, closes and opens the "⋯" from where they are. */
  condensed?: boolean;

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
  // What the tree draws only while the header is whole - the project, the ancestors with the
  // parent's title, and the fold - as one value on the row, which both shapes draw, so the
  // identity block reads a change of it while the band is slim, as the ancestors' read landing,
  // and measures the height it draws whole again (`useIdentityBlock`).
  const wholeTree = JSON.stringify([project, drawn, folded]);
  return (
    // The tree takes the room the row's acts leave, wrapping inside that room rather than
    // pushing Pin, Close issue or "⋯" onto another line at 1024 and 1146 px. From a 768 px
    // frame those acts stand at the tree's first line; its keys, the copy control beside the
    // issue's key and the parent's word-cut title stay whole. Below a 768 px frame the phone's
    // layout is unchanged: the tree keeps one line, the acts are marks, and Copy reference stays
    // in "⋯".
    <div
      className="flex min-h-[22px] min-w-0 items-center gap-x-2 gap-y-2 layout-md:items-start layout-md:gap-y-1"
      data-testid="issue-identity"
      {...{ [WHOLE_TREE_ATTRIBUTE]: wholeTree }}
    >
      <ShellNavigationButton className={pageHeaderControl} />
      {/* Below a 768 px frame the tree does not wrap inside itself (`flex-nowrap`) and its gaps
          are a step narrower: the copy control wrapped under the keys there and stood on a
          line of its own, with the row's acts centred on a second
          (`header-481-new-390x844-whole-1.png`). The copy control itself is drawn only from a
          768 px frame up: the design's 390 px picture draws the crumb as the parent's key, the
          issue's key and the acts at its right (`accepted-step9b.md` row 4), and the "⋯" holds
          Copy reference one press away (11.3). */}
      <div
        className={`flex min-w-0 flex-auto flex-nowrap items-center gap-x-1 gap-y-2 text-xs leading-[18px] font-medium layout-md:min-h-7 layout-md:flex-1 layout-md:flex-wrap layout-md:gap-x-2 ${pageQuietText}`}
      >
        {/* The project and the "›" after it are the two parts of the tree the phone's picture
            draws none of: it begins at the parent (18.1's 390 px pictures draw
            "INFRA-222 › INFRA-481" and "… › AHXV6-19 › AHXV6-1393"), and the navigation this
            row opens reaches the project's own page. The band that stays draws neither, nor the
            ancestors below: it is the key and the title on one line. */}
        {condensed ? null : (
          <>
            <span
              className="hidden min-w-0 [overflow-wrap:anywhere] layout-md:inline"
              {...authorText}
            >
              {project}
            </span>
            <span aria-hidden="true" className="hidden shrink-0 layout-md:inline" {...pageChrome}>
              ›
            </span>
          </>
        )}
        {(condensed ? [] : drawn).map((ancestor, index) => (
          <span
            className="flex min-w-0 shrink-0 flex-nowrap items-center gap-x-1 gap-y-2 layout-md:shrink layout-md:flex-wrap layout-md:gap-x-2"
            key={ancestor.key}
          >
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
                  is cut after a whole word, with an ellipsis: a 200-character parent title laid
                  out whole made row one's crumb the widest thing on the row, and the row
                  wrapped, which put "⋯" on a line of its own above the title
                  (dispatch://INFRA-6758/comment/b33d8bfe-1490-4b89-ae77-d958102e50c8, fault 4).
                  The cut holds the crumb to a width the row has room for at 1024 px, so Pin,
                  Close issue and "⋯" keep the breadcrumb's line; nothing else on the row is
                  ever drawn short, the key and the project included.

                  The cut is the page's own (`chipWords`), at a word and never inside one: the
                  CSS cut it was ended mid-word, "…copies only the iss…"
                  (`header-481-new-1440x900-whole-1.png`; the design's Part 5, 21.2 rule 4, "it
                  ends in '…' after whole words where it can"). The words drawn are a mark of
                  the title and not the title, so they are hidden from assistive technology and
                  the whole title stands beside them, in the link's accessible name, where a
                  reader who cannot see it is told it; the link opens the parent's page, and no
                  element of this page carries a tooltip (root R6; the INFRA-6758 architect,
                  2026-12-03, dispatch://INFRA-6758/comment/b2241d92-8d4a-4d19-aa96-4bb091dd9f03).

                  At 760 px and below the cut words are drawn nowhere: the picture of the
                  design's 18.1 draws the tree there as the parent's key, the issue's key and
                  the copy control, with Pin, "Close issue" and the "⋯" at its right on the same
                  line (11.1 row 9). Drawn, even cut to 288 px, they took the row's width and
                  pushed those three onto a line of their own, which made the header 238 px
                  around the title against the 220 px the picture draws. */}
              {ancestor.title === undefined || index !== drawn.length - 1 ? null : (
                <>
                  {" "}
                  <span
                    aria-hidden="true"
                    className={`hidden align-bottom whitespace-nowrap layout-md:inline-block ${pageInkText}`}
                    data-breadcrumb-title=""
                  >
                    {chipWords(ancestor.title, CRUMB_TITLE_LIMIT)}
                  </span>
                  <span className="sr-only">{ancestor.title}</span>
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
          className="ds-control hidden! size-7 min-h-7! min-w-7! layout-md:inline-flex!"
          primary={{ label: `issue key ${issueKey}`, value: issueKey }}
          route={{ key: issueKey, kind: "issue" }}
        />
      </div>
      {/* The header's own acts, at the right of the tree (the design's 11.1 row 9): Pin and
          Close issue, then the "⋯" with the acts a reader needs rarely. */}
      {controls}
      <IssueActionsMenu
        actions={actions}
        extra={
          /* Copy reference, under Set the parent and Agents following (the design's 11.3, "Set
             the parent, copy the reference"; INFRA-6758's architect, ruling 4: "The header's
             '⋯' menu holds Set the parent and Copy reference"). The control copies the
             issue's `dispatch://` reference and says "Copied" in its own box, so the menu's
             row is the control itself and names what it copies. The copy control beside the
             key copies the key on a plain press, which is a different act. */
          <CopyRefButton
            // The row's own height wins over the copy control's shared floors, 44 px and 32 px
            // from `layout-md`, which drew this one action 32 px tall at 1024 px where every
            // other is 44 (`ISSUE_ACTION_ROW`; the design's Part 5, 21.2 rules 1 and 3): `!` on
            // both ends of the row's rule, so the menu's shape holds below a frame width of
            // 1280 px and gives way to the desktop control height above it.
            className={`${ISSUE_ACTION_ROW} min-h-11! @min-[1280px]/frame:min-h-0! ${pageRowHoverBg} ${pageInkText}`}
            route={{ key: issueKey, kind: "issue" }}
          />
        }
        onOpen={onActionsOpen}
      />
    </div>
  );
}
