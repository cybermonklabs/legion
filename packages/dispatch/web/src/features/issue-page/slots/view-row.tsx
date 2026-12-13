import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, type RefObject, useLayoutEffect, useMemo, useRef } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { pagePaperBg } from "../../../theme/classes";
import { framePageInset, frameRailOffset, pageLineBorder } from "../../../theme/shell-classes";
import { parseIssuePath } from "../../refs/page-routes";
import { OutlineSheet } from "../contents-frame";
import { IssuePresets } from "../IssuePresets";
import { HEADER_SCROLLS_QUERY } from "../identity-block";
import { issueAddress } from "../issue-address";
import { useOutlineReads } from "../outline-reads";
import { useContentsPaneFit, useFrameQuery } from "../page-frame";
import { type Filter, filterSignals, type PresetSignal } from "../presets";
import type { SlotProps } from "../slot-props";
import { useWaitingCount } from "../threads/ThreadList";
import { useIssueKeymap } from "../useIssueKeymap";
import { useFollowing } from "./following";
import { useTakeViewPress, useViewPress } from "./view-press";

/**
 * The view row (R2, R11): the view controls - Dashboard first, Conversation with no count, the
 * four filter controls with signals from the issue's tree, and Threads with a count of its own -
 * and Keys (`IssuePresets.tsx`). With no view on, the Outline control stands in the row wherever
 * the Contents pane does not stand beside the body (`contents-frame.tsx`). The row binds the
 * views' chords (`useIssueKeymap.ts`).
 *
 * The filter signals wait for the tree's reads (`readsHeld`): a read still out or failed leaves
 * nodes missing from the counts. They also wait for the reader's login: `tree-drafts.ts` marks no
 * decision `waiting` until the login answers, so the Decisions flag would omit decisions that
 * need review. Under a words filter (`?q=`) they wait for the names (`namesHeld`), since the
 * names supply the words of plan tasks and callouts. Without a words filter the counts do not
 * depend on the names.
 *
 * The Threads control's count is read off no tree (dispatch://INFRA-5704/spec#b-r-control): it is
 * the number of the rows of Waiting on me, which the row reads itself (`useWaitingCount`) over the
 * read that Dashboard's threads and the header's count send, so the page still sends that read
 * once. So it is drawn whether or not the tree's reads hold, and never at 0 or while that read
 * has not answered.
 *
 * The row's rule runs the column's whole width, as the prototype's `#tabs` does, and its
 * controls keep the page's inset. It stands in the page frame P, clear of the rail by its own
 * margin, and lays itself out by P. At 760 px and below it stays at the top of the screen as the
 * page scrolls; above, it scrolls away with the header. While it stays it stands over the page
 * and under the navigation's backdrop (`z-20`), so an open navigation dims it as it dims the
 * page, and its height is published (`VIEW_ROW_HEIGHT_PROPERTY`).
 *
 * Whether the Outline control stands is the body's: the row reads the Contents pane's fit on the
 * body frame B (`useContentsPaneFit`), as the pane does (`IssueContentsPane`), so where the
 * outline is drawn exactly one of the two stands.
 */
export function ViewRowSlot({ issue, route }: SlotProps): ReactNode {
  const { hash, search } = useLocation();
  const { filter } = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  return <ViewRowCounts filter={filter} issue={issue} />;
}

/** Counts follow the issue and the words filter, not the view selected by the address. */
const ViewRowCounts = memo(function ViewRowCounts({
  filter,
  issue,
}: Pick<SlotProps, "issue"> & { readonly filter: string }): ReactNode {
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  // Decisions' flag counts the decisions marked `waiting` for the reader.
  const viewer = useQuery(whoAmIQuery()).data?.login;
  // The four filter signals follow `?q=` and stay hidden until their reads are ready.
  const signals = useMemo(
    () =>
      readsHeld && viewer !== undefined && (namesHeld || filter === "")
        ? filterSignals(root, filter)
        : undefined,
    [filter, namesHeld, readsHeld, root, viewer]
  );
  // The Threads control's count, by Threads' own rule over the reader's unread threads (R1).
  const waiting = useWaitingCount(issue.key, issue.project);
  return <ViewRowControls issue={issue} signals={signals} threads={threadsSignal(waiting)} />;
});

/** Read the live route below the count boundary, as the row's key bindings do, and the press of
 *  a view control the page's stage took and has not followed yet (`useViewPress`), whose view the
 *  row draws as the one on from that press's own commit. The row hands each press of a control to
 *  that stage (`useTakeViewPress`). */
function ViewRowControls({
  issue,
  signals,
  threads,
}: Pick<SlotProps, "issue"> & {
  readonly signals: Readonly<Record<Filter, PresetSignal>> | undefined;
  readonly threads: PresetSignal | undefined;
}): ReactNode {
  const { hash, pathname, search } = useLocation();
  const following = useFollowing();
  const press = useViewPress(following);
  const takePress = useTakeViewPress();
  const route = parseIssuePath(pathname, search);
  const fit = useContentsPaneFit();
  const row = useRef<HTMLDivElement | null>(null);
  useViewRowHeight(row);
  useIssueKeymap(issue.key);
  if (route === undefined) return null;
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const active = press?.preset ?? address.preset;
  return (
    <div
      className={`border-b ${frameRailOffset} ${framePageInset} ${pageLineBorder} ${pagePaperBg} @max-[761px]/frame:sticky @max-[761px]/frame:top-0 @max-[761px]/frame:z-[19]`}
      data-issue-view-row=""
      ref={row}
    >
      <IssuePresets
        active={active}
        issueKey={issue.key}
        // The Outline control stands only beside the outline: every filter draws its own view, and
        // Dashboard draws none.
        outline={
          fit?.stands === true || active !== "conversation" ? undefined : (
            <OutlineSheet slot={{ issue, route }} />
          )
        }
        signals={signals}
        takePress={takePress}
        threads={threads}
      />
    </div>
  );
}

/** The Threads control's signal (R1): its count, then `FILTER_SIGNAL_WORDS.new_replies`. None
 *  where the count is 0 or its read has not answered, so the control then draws its name alone. */
function threadsSignal(count: number | undefined): PresetSignal | undefined {
  return count === undefined || count === 0 ? undefined : { count, unit: "new_replies" };
}

/**
 * How tall the view row is while it stays at the top of the screen, at 760 px and below, and
 * `0px` while it scrolls away with the header: a custom property on the document element beside
 * `--issue-identity-height` (`identity-block.ts`). `styles.css` sets the new page's
 * `scroll-padding-top` from the two, so what a scroll brings into view (`scrollIntoView`) stands
 * below everything that stays, and gives the row's own controls a top scroll margin of minus this
 * height, so a focus that enters the row scrolls no page (decision 113 of the parts). Unset while
 * no view row is drawn.
 */
const VIEW_ROW_HEIGHT_PROPERTY = "--issue-view-row-height";

/**
 * Publishes `VIEW_ROW_HEIGHT_PROPERTY` for `ref`, the view row's own box, as `useIdentityBlock`
 * publishes the band's height: in a layout effect, so the first frame already carries it, then
 * again whenever the row's size changes and whenever the width crosses `HEADER_SCROLLS_QUERY`,
 * where the row starts or stops staying.
 */
function useViewRowHeight(ref: RefObject<HTMLElement | null>): void {
  const narrow = useFrameQuery(HEADER_SCROLLS_QUERY);
  useLayoutEffect(() => {
    const row = ref.current;
    if (row === null) return;
    const publish = () => {
      const stays = narrow || getComputedStyle(row).position === "sticky";
      document.documentElement.style.setProperty(
        VIEW_ROW_HEIGHT_PROPERTY,
        `${stays ? Math.round(row.getBoundingClientRect().height) : 0}px`
      );
    };
    const sizes = new ResizeObserver(publish);
    sizes.observe(row);
    publish();
    return () => {
      sizes.disconnect();
      document.documentElement.style.removeProperty(VIEW_ROW_HEIGHT_PROPERTY);
    };
  }, [narrow, ref]);
}
