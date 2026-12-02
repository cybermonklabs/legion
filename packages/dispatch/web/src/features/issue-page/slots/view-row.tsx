import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useLayoutEffect, useMemo, useRef } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { pagePaperBg } from "../../../theme/classes";
import { pageLineBorder } from "../../../theme/shell-classes";
import { useAddressTarget } from "../address-target";
import { drawsContents, OutlineSheet, PAGE_INSET, usePane } from "../contents-frame";
import { useWatchReaderPlace } from "../current-point";
import { HeadingLine } from "../heading-line";
import { IssuePresets } from "../IssuePresets";
import { issueAddress } from "../issue-address";
import { useOutlineReads } from "../outline-reads";
import { filterSignals, type PresetSignal } from "../presets";
import type { SlotProps } from "../slot-props";
import { useWaitingCount } from "../threads/ThreadList";
import { useIssueKeymap } from "../useIssueKeymap";
import { useOfferedFilter, useStateOn, useWriteState, useWriteWords } from "../view-row-tools";

/**
 * The view row (R2, R11): the view controls - Dashboard first, Conversation with no count, the
 * four filter controls with signals from the issue's tree, and Threads with a count of its own -
 * and Keys (`IssuePresets.tsx`). Wherever the Contents pane does not stand under a view that
 * draws the Contents list (`contents-frame.tsx`'s `usePane`, `drawsContents`), the Outline
 * control stands first, at its left (design part 3.1). The row binds the views' chords
 * (`useIssueKeymap.ts`).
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
 * controls keep the page's inset. It stays at the top of the screen at every width as the page
 * scrolls (design part 3): under the identity block from 761 px
 * (`identity-block.ts`'s `--issue-identity-block-height`), and at the top at 760 px and below,
 * where the header scrolls away. It stands over the page and under the navigation's backdrop
 * (`z-20`), so an open navigation dims it as it dims the page, and its height is published
 * (`VIEW_ROW_HEIGHT_PROPERTY`).
 *
 * The view's one Filter control stands at the row's right end at every width (design part 5):
 * its menu holds part N's filter by words (`IssuePresets.tsx`'s `WordsFilter`, which writes
 * `?q=` by `view-row-tools.tsx`'s `useWriteWords`) and the states the view drawn hands it
 * (`useOfferedFilter`), one of which a press turns on as `?state=` (`useWriteState`).
 * Dashboard and Threads draw no outline and so no Outline control (root R14), and no Filter
 * control. Under the row hangs the heading line (`heading-line.tsx`), which names the group at
 * the top of the column once its own first line has scrolled under the row, from the tree the
 * row holds.
 *
 * The page's reader's place is watched here, for the whole page, whatever view is on and
 * whether the Contents pane stands or not (`useWatchReaderPlace`): the node of the row at the
 * top of the content column, or the node the address names while it is on the screen.
 */
export function ViewRowSlot(props: SlotProps): ReactNode {
  const { issue, route } = props;
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  useWatchReaderPlace(useAddressTarget(root, address).reveal?.at(-1)?.id);
  // Decisions' flag counts the decisions marked `waiting` for the reader.
  const viewer = useQuery(whoAmIQuery()).data?.login;
  // The four filter signals follow `?q=` and stay hidden until their reads are ready.
  const signals = useMemo(
    () =>
      readsHeld && viewer !== undefined && (namesHeld || address.filter === "")
        ? filterSignals(root, address.filter)
        : undefined,
    [address.filter, namesHeld, readsHeld, root, viewer]
  );
  // The Threads control's count, by Threads' own rule over the reader's unread threads (R1).
  const waiting = useWaitingCount(issue.key, issue.project);
  const threads = threadsSignal(waiting);
  const pane = usePane();
  const row = useRef<HTMLDivElement | null>(null);
  useViewRowHeight(row);
  useIssueKeymap(issue.key);
  const onFilterChange = useWriteWords();
  const onStateChange = useWriteState();
  const states = useOfferedFilter();
  const stateOn = useStateOn();
  // Wherever the pane does not stand, the Outline control stands first in the row.
  const on = address.preset;
  const outline = drawsContents(on) && !pane.stands;
  return (
    <div
      className={`sticky top-[var(--issue-identity-block-height,0px)] z-[19] border-b ${PAGE_INSET} ${pageLineBorder} ${pagePaperBg}`}
      ref={row}
    >
      <IssuePresets
        active={on}
        filter={address.filter}
        filterMenu={
          drawsContents(on) ? { onFilterChange, onStateChange, stateOn, states } : undefined
        }
        issueKey={issue.key}
        outline={outline ? (compact) => <OutlineSheet compact={compact} slot={props} /> : undefined}
        signals={signals}
        threads={threads}
      />
      <HeadingLine issue={issue} root={root} />
    </div>
  );
}

/** The Threads control's signal (R1): its count, then `FILTER_SIGNAL_WORDS.new_replies`. None
 *  where the count is 0 or its read has not answered, so the control then draws its name alone. */
function threadsSignal(count: number | undefined): PresetSignal | undefined {
  return count === undefined || count === 0 ? undefined : { count, unit: "new_replies" };
}

/**
 * How tall the view row is, which stays at the top of the screen at every width: a custom
 * property on the document element beside `--issue-identity-height` (`identity-block.ts`).
 * `styles.css` sets the new page's `scroll-padding-top` from the two, so what a scroll brings
 * into view (`scrollIntoView`) stands below everything that stays, and gives the row's own
 * controls a top scroll margin of minus this height, so a focus that enters the row scrolls no
 * page (decision 113 of the parts). Unset while no view row is drawn.
 */
const VIEW_ROW_HEIGHT_PROPERTY = "--issue-view-row-height";

/**
 * Publishes `VIEW_ROW_HEIGHT_PROPERTY` for `ref`, the view row's own box, as `useIdentityBlock`
 * publishes the band's height: in a layout effect, so the first frame already carries it, then
 * again whenever the row's size changes.
 */
function useViewRowHeight(ref: RefObject<HTMLElement | null>): void {
  useLayoutEffect(() => {
    const row = ref.current;
    if (row === null) return;
    const publish = () => {
      document.documentElement.style.setProperty(
        VIEW_ROW_HEIGHT_PROPERTY,
        `${Math.round(row.getBoundingClientRect().height)}px`
      );
    };
    const sizes = new ResizeObserver(publish);
    sizes.observe(row);
    publish();
    return () => {
      sizes.disconnect();
      document.documentElement.style.removeProperty(VIEW_ROW_HEIGHT_PROPERTY);
    };
  }, [ref]);
}
