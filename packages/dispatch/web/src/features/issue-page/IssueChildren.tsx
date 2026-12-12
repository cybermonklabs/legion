import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";

import type { IssueChild } from "../../api/types";
import { StatusGlyph } from "../../components/StatusGlyph";
import { pageKindTag } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "../issue/text-marks";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { PROPERTY_LABELS } from "./page-structure";
import { issueStatusWord } from "./page-words";

/**
 * What a child issue's row of the outline draws beside its title (R12, the
 * architect's ruling 5, the prototype's `.kr`): the children are one group of rows of the outline,
 * each child a row the reader focuses and moves through as any other, and no section above the
 * outline. The row's words are the child's title (`tree-drafts.ts`'s `addChildren`); after them,
 * in the margin's small grey, how it stands, what blocks it and who holds it
 * (`ChildIssueFacts`); and its key stands before the title, a link to its own page, in the unit
 * `ChildIssueLead` draws (`[data-child-lead]`). The header keeps the children's bar and both
 * counts (R13).
 *
 * Every colour is the page's own palette: the key in the child kind's colour, the keys that
 * block it in the ink with the bullets' grey under them, as a link in a node's words is drawn,
 * and its holder in the row's grey, as words with no link (R5). Each link is out of the tab
 * order, as every control inside a row of the outline is, unless `tabStops` holds: a view that
 * no tree's keys reach keeps them in it (R9).
 */

/** The key of a child issue, which stands before its title in `ChildIssueLead`
 *  (`[data-child-lead]`): the child's own page, in the child kind's colour (the prototype's
 *  `tagH`). */
function ChildIssueTag({
  child,
  tabStops = false,
}: {
  child: IssueChild;
  tabStops?: boolean;
}): ReactNode {
  return (
    <Link
      className={`dispatch-inline-link font-semibold whitespace-nowrap ${pageKindTag.child}`}
      data-child-key=""
      tabIndex={tabStops ? undefined : -1}
      to={buildIssuePath({ key: child.key, kind: "issue" })}
      {...authorText}
    >
      {child.key}
    </Link>
  );
}

/**
 * What stands before a child's title on its row: the child's status mark, its key, and the
 * status in a word after the key. An issue is its status mark, its key and its title, in that
 * order, and this row drew the title first, the status word after it and the key at the end of
 * the row, with no mark at all (the design's Part 5, 21.2 rule 5 and 22.9 fault 1, which says
 * the word after the key because one mark draws both Triage and Backlog; the triage's
 * item 54). The key is the row's one link, as it was as the row's tag; the mark and the word
 * are the page's own chrome beside it. The mark is decorative so the status is spoken only
 * by the word. The "·" keeps the words on both sides of it, so no line of a wrapped row begins
 * or ends with one (22.2 fault 6).
 */
export function ChildIssueLead({
  child,
  tabStops = false,
}: {
  child: IssueChild;
  tabStops?: boolean;
}): ReactNode {
  return (
    <span data-child-lead="">
      <StatusGlyph
        className="mr-1 inline-block align-[-3px]"
        decorative
        set="rings"
        status={child.status}
      />
      <ChildIssueTag child={child} tabStops={tabStops} />
      <span className="whitespace-nowrap" {...pageChrome}>
        {` · ${issueStatusWord(child.status)} · `}
      </span>
    </span>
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
  tabStops = false,
}: {
  child: IssueChild;
  tabStops?: boolean;
}): ReactNode {
  const blockers = child.needs ?? [];
  return (
    <span
      className={`ml-1.5 text-xs leading-6 [overflow-wrap:anywhere] ${pageQuietText}`}
      data-child-facts=""
      data-child-status={child.status}
    >
      {blockers.length === 0 ? null : (
        // Two keys run together read as one key ("CORE-2CORE-3"), so each follows the last
        // after a comma and a space, as a reader reads a list of keys in a line of text.
        <span data-testid="issue-child-blocked-by">
          <span {...pageChrome}>{PROPERTY_LABELS.blocked_by}</span>{" "}
          {blockers.map((key, index) => (
            <Fragment key={key}>
              {index === 0 ? null : ", "}
              <Link
                className={`dispatch-inline-link underline decoration-page-bullet underline-offset-[3px] ${pageInkText}`}
                tabIndex={tabStops ? undefined : -1}
                to={buildIssuePath({ key, kind: "issue" })}
                {...authorText}
              >
                {key}
              </Link>
            </Fragment>
          ))}
        </span>
      )}
      {/* `== null`: a Dispatch older than this contract answers a child nobody holds with
          `claim: null`, and during a rollout two builds answer one load balancer
          (`e2e/two-builds.multiprocess.e2e.ts`). */}
      {child.claim == null ? null : (
        <span>
          {/* The "·" parts one fact from the last, so it is drawn only where a fact stands
              before this one: the status word moved before the title with the key, and a line
              that begins with "·" says nothing (the design's Part 5, 22.2 fault 6). */}
          {blockers.length === 0 ? null : <span {...pageChrome}> · </span>}
          <span {...pageChrome}>{PROPERTY_LABELS.claim}</span>{" "}
          <span data-child-holder="" {...authorText}>
            <AgentName actor={child.claim.actor} author kind="static" />
          </span>
        </span>
      )}
    </span>
  );
}
