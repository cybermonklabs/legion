import type { Key, ReactNode } from "react";

import type { IssueChild } from "../../api/types";
import { pageInkText, pageKindTag, pageQuietText } from "../../theme/classes";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/routes";
import { authorText, PROPERTY_LABELS, pageChrome } from "./page-structure";
import { issueStatusWord } from "./page-words";
import { rowLink, type ViewFollowing } from "./view-follow";

/**
 * What a child issue draws beside its title, on its row of the outline and on its entry of the
 * children's section above the outline (`children-section.tsx`, R14; the architect's ruling 5,
 * the prototype's `.kr`). The outline draws each child as a row where the tree places it, one the
 * reader focuses and moves through as any other. The row's words are the child's title
 * (`tree-read/tree-nodes.ts`); after them, in the margin's small grey, how it stands, what blocks
 * it and who holds it (`ChildIssueFacts`). The section's entry leads with the child's key, a link
 * to its own page (`ChildIssueTag`); the row's tag is the key too, which opens the child in the
 * section (`NodeRow.tsx`). The header keeps the children's bar and both counts (R13).
 *
 * Every colour is the page's own palette: the key in the child kind's colour, the keys that
 * block it in the ink with the bullets' grey under them, as a link in a node's words is drawn,
 * and its holder in the row's grey, as words with no link (R5). Each link is out of the tab
 * order, as every control inside a row of the outline is, unless `tabStops` holds: a view that
 * no tree's keys reach keeps them in it (R9).
 */

/** The key of a child issue as its entry of the children's section leads with it: the child's
 *  own page, in the child kind's colour (the prototype's `tagH`). Under a view, its link is the
 *  view's (`follow`, `rowLink`); `listKey` keys it where a list draws it among others. */
export function ChildIssueTag({
  child,
  follow,
  listKey,
  tabStops = false,
}: {
  child: Pick<IssueChild, "key">;
  follow?: ViewFollowing;
  listKey?: Key;
  tabStops?: boolean;
}): ReactNode {
  return rowLink(
    follow,
    buildIssuePath({ key: child.key, kind: "issue" }),
    {
      className: `dispatch-inline-link font-semibold whitespace-nowrap ${pageKindTag.child}`,
      "data-child-key": "",
      tabIndex: tabStops ? undefined : -1,
      ...authorText,
      children: child.key,
    },
    listKey
  );
}

/**
 * How a child stands, what blocks it and who holds it, after its title on its row, each in the
 * page's own words and the child's own values. A part a child has no value for is not drawn:
 * the issue read leaves `needs` out for a child that waits on nothing and `claim` out for one
 * nobody holds. The holder is named as the page names an author (`AgentName`'s `author`): by a
 * session's title or a person's login, never by a session's id, and in no link, since the row's
 * one link to the child is its key. The keys and the holder can hold a run no space breaks, so a
 * part breaks inside a word only where no space will do (`overflow-wrap: anywhere`), and the page
 * never scrolls sideways (R17).
 */
export function ChildIssueFacts({
  child,
  follow,
  tabStops = false,
}: {
  child: IssueChild;
  /** The view's follower of the links, where the facts stand in a view (`rowLink`). */
  follow?: ViewFollowing;
  tabStops?: boolean;
}): ReactNode {
  const blockers = child.needs ?? [];
  return (
    <span
      className={`ml-1.5 text-xs leading-6 [overflow-wrap:anywhere] ${pageQuietText}`}
      data-child-facts=""
      data-child-status={child.status}
    >
      <span {...pageChrome}>{issueStatusWord(child.status)}</span>
      {blockers.length === 0 ? null : (
        // Two keys run together read as one key ("CORE-2CORE-3"), so each follows the last
        // after a comma and a space, as a reader reads a list of keys in a line of text. One
        // keyed list, so no key's link and comma are a fragment of their own.
        <span data-testid="issue-child-blocked-by">
          {[
            <span key="dot" {...pageChrome}>
              {" · "}
            </span>,
            <span key="blocked-by" {...pageChrome}>
              {PROPERTY_LABELS.blocked_by}
            </span>,
            " ",
            ...blockers.flatMap((key, index) => [
              index === 0 ? null : ", ",
              rowLink(
                follow,
                buildIssuePath({ key, kind: "issue" }),
                {
                  className: `dispatch-inline-link underline decoration-page-bullet underline-offset-[3px] ${pageInkText}`,
                  tabIndex: tabStops ? undefined : -1,
                  ...authorText,
                  children: key,
                },
                `link:${key}`
              ),
            ]),
          ]}
        </span>
      )}
      {/* `== null`: a Dispatch older than this contract answers a child nobody holds with
          `claim: null`, and during a rollout two builds answer one load balancer
          (`e2e/two-builds.multiprocess.e2e.ts`). */}
      {child.claim == null ? null : (
        <span>
          <span {...pageChrome}> · </span>
          <span {...pageChrome}>{PROPERTY_LABELS.claim}</span>{" "}
          <span data-child-holder="" {...authorText}>
            <AgentName actor={child.claim.actor} author kind="static" />
          </span>
        </span>
      )}
    </span>
  );
}
