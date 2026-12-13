import { useQuery } from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  type RefObject,
  useDeferredValue,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { pagePaperBg } from "../../../theme/classes";
import { pageLineBorder } from "../../../theme/shell-classes";
import { parseIssuePath } from "../../refs/page-routes";
import { useMediaQuery } from "../../shell/useDialog";
import { CONTENTS_PANE_QUERY, OutlineSheet, PAGE_INSET } from "../contents-frame";
import { IssuePresets } from "../IssuePresets";
import { HEADER_SCROLLS_QUERY } from "../identity-block";
import { issueAddress } from "../issue-address";
import { useOutlineReads, useReadsSettled } from "../outline-reads";
import { type Filter, filterSignals, type PresetSignal } from "../presets";
import type { SlotProps } from "../slot-props";
import { useWaitingCount } from "../threads/ThreadList";
import { useIssueKeymap } from "../useIssueKeymap";
import {
  type ReadsAddress,
  readsAddress,
  useStableReadsAddress,
  useViewPress as useViewReadsPress,
} from "../view-reads";
import { useFollowing } from "./following";
import { useTakeViewPress, useViewPress } from "./view-press";

/**
 * The view row (R2, R11): the view controls - Dashboard first, Conversation with no count, the
 * four filter controls with signals from the issue's tree, and Threads with a count of its own -
 * and Keys (`IssuePresets.tsx`). Below 1024 px, with no view on, the Outline control stands
 * beside the one control (`contents-frame.tsx`). The row binds the views' chords
 * (`useIssueKeymap.ts`).
 *
 * The filter signals wait for the tree's reads (`readsHeld`): a read still out or failed leaves
 * nodes missing from the counts. They also wait for the reader's login: `tree-drafts.ts` marks no
 * decision `waiting` until the login answers, so the Decisions flag would omit decisions that
 * need review. Under a words filter (`?q=`) they wait for the names (`namesHeld`), since the
 * names supply the words of plan tasks and callouts. Without a words filter the counts do not
 * depend on the names. The tree is read as the active view reads it (`view-reads.ts`), so the
 * row sends no read its view does not: each view reads what its counts need of each read -
 * the asks and the coverage without their words where the view draws none, the comments of the
 * decisions document, which hold the changes its review flag counts - and under a words filter,
 * which matches on every node's words, the asks, the coverage and the results whole and the
 * names of every node, so a filtered address keeps every count.
 *
 * A press on a view sends that view's reads from its handler (`useViewPress`), and its control
 * stays busy until those reads settle: a failure answers the press too, while the signals still
 * wait for held answers. The press's own render draws the pressed control current and busy and
 * builds no tree, so it reaches the screen at once: the busy mark is read off the states of the
 * pressed view's reads alone (`useReadsSettled`), and the signals keep the tree of the address the
 * row drew before until the new address's tree is built, in a render React makes after the
 * press's own (`useDeferredValue`). The signals follow the new view's tree from then on.
 *
 * The Threads control's count is read off no tree (dispatch://INFRA-5704/spec#b-r-control): it is
 * the number of the rows of Waiting on me, which the row reads itself (`useWaitingCount`) over the
 * read that Dashboard's threads and the header's count send, so the page still sends that read
 * once. So it is drawn whether or not the tree's reads hold, and never at 0 or while that read
 * has not answered.
 *
 * The row's rule runs the column's whole width, as the prototype's `#tabs` does, and its
 * controls keep the page's inset. At 760 px and below it stays at the top of the screen as the
 * page scrolls; above, it scrolls away with the header. While it stays it stands over the page
 * and under the navigation's backdrop (`z-20`), so an open navigation dims it as it dims the
 * page, and its height is published (`VIEW_ROW_HEIGHT_PROPERTY`).
 */
export function ViewRowSlot({ issue, route }: SlotProps): ReactNode {
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const drawn = useDeferredValue(useStableReadsAddress(readsAddress(address, route, search)));
  return <ViewRowCounts drawn={drawn} issue={issue} />;
}

/** Count only the active view's reads, outside the press's immediate control update. */
const ViewRowCounts = memo(function ViewRowCounts({
  drawn,
  issue,
}: Pick<SlotProps, "issue"> & { readonly drawn: ReadsAddress }): ReactNode {
  const { namesHeld, readsHeld, root } = useOutlineReads(issue, drawn);
  // Decisions' flag counts the decisions marked `waiting` for the reader.
  const viewer = useQuery(whoAmIQuery()).data?.login;
  // The four filter signals follow `?q=` and stay hidden until their reads are ready.
  const signals = useMemo(
    () =>
      readsHeld && viewer !== undefined && (namesHeld || drawn.filter === "")
        ? filterSignals(root, drawn.filter)
        : undefined,
    [drawn.filter, namesHeld, readsHeld, root, viewer]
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
  const parsed = parseIssuePath(pathname, search);
  const route = parsed ?? { key: issue.key, kind: "issue" };
  const paned = useMediaQuery(CONTENTS_PANE_QUERY);
  const row = useRef<HTMLDivElement | null>(null);
  useViewRowHeight(row);
  useIssueKeymap(issue.key);
  const onPress = useViewReadsPress(issue);
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const active = press?.preset ?? address.preset;
  const readsSettled = useReadsSettled(
    issue,
    press === undefined
      ? readsAddress(address, route, search)
      : { filter: "", item: undefined, preset: press.preset, target: undefined }
  );
  if (parsed === undefined) return null;
  return (
    <div
      className={`border-b ${PAGE_INSET} ${pageLineBorder} ${pagePaperBg} max-[761px]:sticky max-[761px]:top-0 max-[761px]:z-[19]`}
      ref={row}
    >
      <IssuePresets
        active={active}
        issueKey={issue.key}
        onPress={onPress}
        // The Outline control stands only beside the outline: every filter draws its own view, and
        // Dashboard draws none.
        outline={
          paned || active !== "conversation" ? undefined : <OutlineSheet slot={{ issue, route }} />
        }
        readsOut={!readsSettled}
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
  useLayoutEffect(() => {
    const row = ref.current;
    if (row === null) return;
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const publish = () => {
      const stays = getComputedStyle(row).position === "sticky";
      document.documentElement.style.setProperty(
        VIEW_ROW_HEIGHT_PROPERTY,
        `${stays ? Math.round(row.getBoundingClientRect().height) : 0}px`
      );
    };
    const sizes = new ResizeObserver(publish);
    sizes.observe(row);
    narrow.addEventListener("change", publish);
    publish();
    return () => {
      sizes.disconnect();
      narrow.removeEventListener("change", publish);
      document.documentElement.style.removeProperty(VIEW_ROW_HEIGHT_PROPERTY);
    };
  }, [ref]);
}
