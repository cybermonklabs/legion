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
import { recordedRowOf } from "../readers-row-record";
import type { SlotProps } from "../slot-props";
import { useWaitingRead } from "../threads/ThreadList";
import { useIssueKeymap } from "../useIssueKeymap";
import { useOfferedFilter, useStateOn, useWriteState, useWriteWords } from "../view-row-tools";
import { useFirstFrame, useOnceTrue } from "./first-frame";

/**
 * The view row (R2, R11): the view controls - Dashboard first, Conversation with no count, the
 * four filter controls with counts from the issue's tree, and Threads with a count of its own -
 * and Keys (`IssuePresets.tsx`). Wherever the Contents pane does not stand under a view that
 * draws the Contents list (`contents-frame.tsx`'s `usePane`, `drawsContents`), the Outline
 * control stands first, at its left (design part 3.1). The row binds the views' chords
 * (`useIssueKeymap.ts`).
 *
 * Each control draws its name and its count and nothing more (root R2, version 194). The filter
 * counts wait for the tree's reads (`readsHeld`): a read still out or failed leaves nodes
 * missing from the counts. They also wait for the reader's login: `tree-drafts.ts` marks no
 * decision `waiting` until the login answers, which Decisions' header counts the decisions to
 * review by. Under a words filter (`?q=`) they wait for the names (`namesHeld`), since the names
 * supply the words of plan tasks and callouts. Without a words filter the counts do not depend
 * on the names. A count whose read failed is not drawn: its control draws its name alone.
 *
 * The Threads control's count is read off no tree (dispatch://INFRA-5704/spec#b-r-control): it is
 * the number of the rows of Waiting on me (`useWaitingRead`), over the read that Dashboard's
 * threads and the header's count send, so the page still sends that read once. The page's one
 * watcher of that number answers it (`WaitingReadProvider`, which `ProvidersSlot` draws), and
 * Threads' header line reads the same watcher (`threads/ThreadsView.tsx`), so the two cannot
 * differ. It is never drawn at 0 or while that read has not answered.
 *
 * The row hands its counts over in one frame (design part 5, "A count that comes after the first
 * paint"), at the page's first frame (`useFirstFrame`, `first-frame.tsx`), which `ProvidersSlot`
 * computes once for the page (`FirstFrameGate`): once the tree's reads, the reader's login and
 * the names have answered or failed, under any filter, and the page's typeface has arrived or 2 s
 * have passed since the navigation's start (`first-frame.tsx`'s bound). Each
 * view's own slot reads the same value before it draws a row (`view-spec.tsx`, `view-plan.tsx`,
 * `view-verification.tsx`, `view-decisions.tsx`, `body.tsx`), so under Conversation and the four
 * filters the row draws its controls, with their counts, in the frame in which the view's rows
 * first draw, whichever reads each view's body draws from, and a view turned on after that frame
 * draws at once; until then the row's line stands empty at its height with no control at all, the
 * Outline control, the
 * Filter control and Keys included (`IssuePresets`'s `held`). Under Dashboard and Threads the
 * controls stand at the first paint with their names alone, so the reader can leave at once, and
 * every count, Threads' too, comes in one frame once the waiting read has answered or failed as
 * well (`useWaitingRead`'s `settled`). Once a row has drawn its controls, or its counts, it keeps
 * them: a read that runs again after a failure (a Retry) puts no control away. The chords that
 * open a view go by its address and act while the row holds no control; `t f` opens the Filter
 * menu in the frame in which the row draws (`useIssueKeymap.ts`).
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
 * The page's reader's place is watched here, for the whole page, whether the Contents pane stands
 * or not (`useWatchReaderPlace`): the node of the row at the top of the content column, or the
 * node the address names while it is on the screen. Only a Contents list reads it, so under a
 * view that draws none (`drawsContents`), where the pane is hidden or not drawn and no Outline
 * control stands, it is not watched.
 */
export function ViewRowSlot(props: SlotProps): ReactNode {
  const { issue, route } = props;
  const { hash, search, state } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  // The page's first frame (`useFirstFrame`), the one gate the view's own rows wait on too.
  const firstFrame = useFirstFrame();
  // The reader stands at the page's top in the frame in which the rows first draw, unless the
  // address names a row or the entry of their history records the row they had (`ReaderRow`):
  // the column's first row is then the place of the Contents pane's mark in that frame, and not
  // a frame or more after it, once the observer has answered (`useWatchReaderPlace`).
  useWatchReaderPlace(
    useAddressTarget(root, address).reveal?.at(-1)?.id,
    firstFrame && recordedRowOf(state) === undefined,
    drawsContents(address.preset)
  );
  // The reader's login: the tree marks no decision `waiting` until it answers.
  const login = useQuery(whoAmIQuery());
  const viewer = login.data?.login;
  // The Threads control's count, by Threads' own rule over the reader's unread threads (R1).
  const { count: waiting, settled: waitingSettled } = useWaitingRead();
  const on = address.preset;
  // Dashboard and Threads draw their controls at the first paint, names alone, since the reader
  // leaves them at once; the other views' rows wait for the first frame, and draw the row in it.
  const standsAtOnce = on === "dashboard" || on === "threads";
  const counted = useOnceTrue(firstFrame && (!standsAtOnce || waitingSettled));
  // The four filter counts follow `?q=` and stay out until their reads are ready, and are made
  // no sooner than the row draws them (`counted`): the row hands them over at the first frame,
  // and counts made before it are drawn by no one.
  const signals = useMemo(
    () =>
      counted && readsHeld && viewer !== undefined && (namesHeld || address.filter === "")
        ? filterSignals(root, address.filter)
        : undefined,
    [address.filter, counted, namesHeld, readsHeld, root, viewer]
  );
  const pane = usePane();
  const row = useRef<HTMLDivElement | null>(null);
  useViewRowHeight(row);
  useIssueKeymap(issue.key);
  const onFilterChange = useWriteWords();
  const onStateChange = useWriteState();
  const states = useOfferedFilter();
  const stateOn = useStateOn();
  // Wherever the pane does not stand, the Outline control stands first in the row.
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
        held={!standsAtOnce && !counted}
        issueKey={issue.key}
        outline={outline ? (compact) => <OutlineSheet compact={compact} slot={props} /> : undefined}
        signals={counted ? signals : undefined}
        threads={counted ? threadsSignal(waiting) : undefined}
      />
      <HeadingLine issue={issue} root={root} />
    </div>
  );
}

/** The Threads control's count (R1). None where the count is 0 or its read has not answered, so
 *  the control then draws its name alone, and Threads' header line draws none either. */
function threadsSignal(count: number | undefined): PresetSignal | undefined {
  return count === undefined || count === 0 ? undefined : { count };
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
