import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { parseIssuePath } from "../refs/page-routes";
import { issueAddress } from "./issue-address";
import { STAGE_VIEW_ATTRIBUTE } from "./tree-focus";

/**
 * What the tests of a move to another view share (`IssuePresets.test.tsx`,
 * `useIssueKeymap.test.tsx`, `IssueThreeThings.test.tsx`): a stand-in for the stage, and a record
 * of where the focus stood as each address first drew, which tell whether the move took the focus
 * off the view it leaves (`tree-focus.ts`'s `leaveTheView`).
 */

/** The stage (`slots/stage.tsx`'s `StageSlot`) by its mark (`STAGE_VIEW_ATTRIBUTE`), which names
 *  the view it draws, holding one row of it: the outline's, in the body's own mark
 *  (`data-issue-body`), at each address of `outlineAt`, where the mark names Conversation; and the
 *  row of the view the address turns on (`issueAddress`) at every other. Each view is drawn anew
 *  as the address turns another on, as the stage draws each, so the commit that draws it takes the
 *  last one's row out; the outline stays drawn from one address of `outlineAt` to another, and a
 *  view from one of its own addresses to another. */
export function StandInStage({ outlineAt }: { outlineAt: readonly string[] }): ReactNode {
  const { hash, pathname, search } = useLocation();
  const outline = outlineAt.includes(pathname);
  const route = parseIssuePath(pathname, search);
  const view =
    outline || route === undefined
      ? "conversation"
      : issueAddress(route, search, hash, undefined).preset;
  return (
    <div
      className="contents"
      key={outline ? "outline" : view}
      {...{ [STAGE_VIEW_ATTRIBUTE]: view }}
    >
      {outline ? (
        <div data-issue-body="">
          <button type="button">a row of the outline</button>
        </div>
      ) : (
        <button type="button">a row of the view</button>
      )}
    </div>
  );
}

/** Where the focus stood as the router moved to each address: read as that address is first
 *  rendered, before the commit that draws it takes out what the stage drew. */
export function FocusAsAddressDraws({ seen }: { seen: Map<string, Element | null> }): ReactNode {
  const { pathname } = useLocation();
  if (!seen.has(pathname)) seen.set(pathname, document.activeElement);
  return null;
}
