import {
  type MouseEvent,
  type ReactNode,
  type RefObject,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { afterComponents } from "../../../components/after-components";
import {
  abortOnReaderAct,
  focusForFollowing,
  useDelayedFocus,
} from "../../../components/reader-acts";
import { takeRoutePress } from "../../../lib/browser-timings";
import { pageMutedText } from "../../../theme/shell-classes";
import { pageChrome } from "../../issue/text-marks";
import { focusIsLoose, focusOnDocument, isPageMainFocus } from "../../shell/roving";
import { DocumentStages } from "../document-stage";
import { blurForKeptSlot } from "../focused-node";
import { bringOnScreen } from "../identity-block";
import { issueAddress } from "../issue-address";
import { ANSWER_LINES, PRESET_NAMES, type Preset } from "../page-words";
import { useFollowingReaderActs } from "../reader-acts";
import type { SlotProps } from "../slot-props";
import { FAILED_READ_RETRY, focusUnplaced, TAB_STOP_ROW } from "../tree-focus";
import { BodySlot } from "./body";
import { FailedLineLeaves } from "./failed-read-line";
import { useFollowing } from "./following";
import { ViewDashboardSlot } from "./view-dashboard";
import { ViewDecisionsSlot } from "./view-decisions";
import { ViewPlanSlot } from "./view-plan";
import { useViewPress, useViewPresses, type ViewPress } from "./view-press";
import { ViewSpecSlot } from "./view-spec";
import { ViewThreadsSlot } from "./view-threads";
import { ViewVerificationSlot } from "./view-verification";

/**
 * The stage: the outline, or one view in its place, never both. The `preset` the address opens
 * chooses one slot - or, until its move follows the address, the preset of a press of a view
 * control the stage took (`useTakeViewPress`): the body, which draws the outline, with no view
 * on, and that view's own slot under Dashboard, Spec, Verification, Plan, Decisions or Threads.
 * Each slot draws its own measure, so the stage adds no box and no width. A view whose slot is
 * not filled yet draws nothing.
 *
 * A change of view first draws its loading line while the view row names the destination: the
 * address names it already where the address changed - a chord, a link, Back - and a press of a
 * view control the stage takes names it from the press alone, with the address as it was, so
 * neither the router's move nor any reader of the address draws in the press's task. Its body
 * mounts a frame and a task later (`useViewMount`), not in the click or the frame's pre-paint
 * callback, and a press's move to the view's address commits in that task, before the mount, or
 * at the reader's first act before it. That mount commits in its task, with the view's effects,
 * so the view's stage runs its take of the focus there (`ViewStage`), before the next frame, in
 * which the chord that opened the view finds the view's tree (`reachPart`, `useIssueKeymap.ts`).
 * Until then the slot drawn before the change stays mounted, hidden and never drawn again
 * (`KeptSlot`), and the mount's commit takes it away: the click's commit draws the loading line
 * and the view row and leaves that slot's unmount to the mount's task.
 * The page's first view mounts in its first commit, with no loading line, and an outline already
 * drawn stays mounted where the next preset draws the outline too. Documents and the watch of the
 * reader's acts stay above this boundary throughout the switch.
 *
 * An address that names a node beside a view's own address and opens no document - an item
 * beside it (`?ask=`, `?comment=`), as `documentItemPath` writes the address of an item of the
 * spec, or a `#b-` fragment on it - is the outline's on that node (`issue-address.ts`). A view
 * whose part has not filled its slot draws nothing to land on, which left the reader on the
 * page's body: under such a view the stage draws the body, which lands on the node, or says in
 * the outline's place that the tree holds none. A view whose part has filled its slot draws the
 * node in its own tree, with the focus on the row it lands on or on its tree's tab stop, and says
 * whether its tree draws the node (`ViewSlotProps.onAddressDrawn`) once every read it needs has
 * settled, held or refused (`useOutlineReads`'s `readsSettled`): before that the node may not
 * have arrived, and the outline's fallback waits for those reads too (`useAddressFallback`). A
 * refused read that rows come from (`FailedRead.placesRows`) and that the view draws no failed
 * read's line of its own for is no row of the view: where one stands refused, the view says its
 * tree draws no node, and the outline is drawn in its place with that read's line and Retry, as
 * under a view whose part has not filled its slot. Where only reads the view draws its own line
 * for stand refused, the view says nothing and keeps its line, whose Retry takes the focus
 * (`ViewStage`). The stage takes the first thing the view says for each following of the address
 * (`useFollowing`: the location's key with the address) and none after it, so a view may say it
 * again on any render once its reads have settled. Where its tree draws no node - an item the
 * issue holds none of, an item of another issue, an id written short, an item whose read failed,
 * a turn of a thread the history holds (`agents-only.ts`), a block no node carries - the stage
 * draws the body in the view's place for the rest of that following, which lands as the outline
 * does; a new following asks the view again.
 *
 * `DocumentStages` stands around the chosen slot: a document has one editor on the page, which
 * the row being edited in takes onto its own stage (`document-stage.tsx`). The outline is drawn
 * in a stage's box as a view is (`StageBox`), so a failed read's line over its tree gives the
 * focus back as it leaves.
 */
export function StageSlot({
  filled = SLOT_FILLED,
  views = VIEW_SLOTS,
  ...props
}: SlotProps & {
  /** Whether each slot's own part has filled it: `SLOT_FILLED` where none is given, and a
   *  view's slot set filled in a test, as that view's part will set it. */
  readonly filled?: SlotsFilled;
  /** The slot each view draws in place of the outline: `VIEW_SLOTS` where none is given, and a
   *  stand-in view in a test, which reads the stage's rule apart from what each view draws. */
  readonly views?: ViewSlots;
}): ReactNode {
  const { hash, pathname, search } = useLocation();
  const following = useFollowing();
  const press = useViewPress(following);
  const address = issueAddress(props.route, search, hash, primarySpec(props.issue)?.slug);
  // The view a press the stage took turns on, until its move follows the view's address, which
  // names no node; else the address's own.
  const preset = press?.preset ?? address.preset;
  // Whether the address names a node beside the view's own address and opens no document, which
  // is the outline's to land on wherever the view draws none of it.
  const beside =
    press === undefined && address.target !== undefined && address.document === undefined;
  // The first answer in each following chooses the slot for the rest of that following.
  // Both slots keep its reader-act watch, per the module doc of `components/focus-place.ts`.
  const told = useRef<string | undefined>(undefined);
  const [undrawn, setUndrawn] = useState<string>();
  const onAddressDrawn = useCallback(
    (drawn: boolean) => {
      if (!beside || told.current === following) return;
      told.current = following;
      if (drawn) return;
      setUndrawn(following);
    },
    [beside, following]
  );
  // The body and each view read the same following's acts, including after a slot replacement;
  // see the module doc of `components/focus-place.ts`.
  const acts = useFollowingReaderActs();
  const swapped = undrawn === following;
  // A Retry owns its read's hand-off, not another following of the address, even Back to the
  // same entry. The outline may inherit it across a slot replacement in the same following,
  // but an independent target read ends it.
  const retryActs = useRef<AbortController | undefined>(undefined);
  const retryFollowing = useRef<string | undefined>(undefined);
  const watchRetry = useDelayedFocus();
  const retry = useCallback(() => {
    retryFollowing.current = following;
    retryActs.current = watchRetry(() => false);
  }, [following, watchRetry]);
  useLayoutEffect(
    () => () => {
      retryActs.current?.abort();
      retryActs.current = undefined;
      retryFollowing.current = undefined;
    },
    [following]
  );
  const outline = beside && (!filled[preset] || swapped);
  const View = outline ? undefined : views[preset];
  const follow = useFollowPress(following, press, acts);
  const { mounting, mounts, waitsToMount } = useViewMount(preset, View === undefined, follow);
  useTakeViewPresses({
    following,
    here: `${pathname}${search}${hash}`,
    preset,
    views,
    waitsToMount,
  });
  return (
    <DocumentStages>
      {mounting ? (
        <p
          aria-busy="true"
          aria-label={PRESET_NAMES[preset]}
          className={`py-4 text-sm ${pageMutedText}`}
          data-view-loading={preset}
          role="status"
          {...pageChrome}
        >
          {PRESET_NAMES[preset]} · {ANSWER_LINES.loading_view}
        </p>
      ) : null}
      <KeptSlot kept={mounting} key={`mount-${mounts}`}>
        {mounting ? null : View === undefined ? (
          <StageBox>
            <BodySlot
              {...props}
              retryActs={swapped && retryFollowing.current === following ? retryActs : undefined}
            />
          </StageBox>
        ) : (
          <ViewStage
            acts={acts}
            key={preset}
            named={press === undefined && address.target !== undefined}
            onRetry={retry}
          >
            <View {...props} acts={acts} onAddressDrawn={onAddressDrawn} />
          </ViewStage>
        )}
      </KeptSlot>
    </DocumentStages>
  );
}

/**
 * The page's first view mounts in its first commit. Each later preset first commits its
 * loading line, then mounts a frame and a task later (`afterComponents`), except where the last
 * commit drew the outline and the new preset draws it too (`drawsBody`, `waitsToMount`): that
 * outline stays mounted and takes the new address at once. Where the preset is a press's the
 * stage took, the task first follows the press's address (`follow`, `useFollowPress`), where the
 * reader's act has not already, so the view mounts at the address that names it. A page whose
 * frames do not come, as a hidden one's may not, mounts `FRAME_WAIT_MS` (`after-components.ts`)
 * and a task later. The mount commits synchronously (`flushSync`), so the passive effects of what
 * it mounts run in its task: `ViewStage`'s take of the focus and its watch of a focus on the
 * view's tree are in place before the next frame, in which the chord that opened the view finds
 * that tree and focuses it (`reachPart`, `useIssueKeymap.ts`). Committed at normal priority, the
 * mount would run them in a later task of React's scheduler, which can come after that frame. A
 * new preset or unmount cancels the wait (the effect's cleanup). A task that runs after a newer
 * preset's commit and before that commit's effects cancel it mounts nothing and follows no press:
 * the state names that newer preset by then, and so does any press the stage holds, and the task
 * leaves both as they are.
 *
 * `mounts` counts the mounts its tasks made, and the stage keys the box it draws its slot in on
 * it (`KeptSlot`): the box that held the slot drawn before the change, kept while `mounting`,
 * goes in the mount's commit, the slot's unmount with it, and the destination mounts in a new
 * one. So a press back to the view just left mounts that view anew, as a new preset does.
 *
 * It also answers whether a switch would wait for its mount (`waitsToMount`): every switch does,
 * but one to a preset that draws the outline (`drawsBody`) where the last commit drew it.
 */
function useViewMount(
  preset: Preset,
  drawsBody: boolean,
  follow: (preset: Preset) => void
): {
  mounting: boolean;
  mounts: number;
  waitsToMount: (drawsBody: boolean) => boolean;
} {
  // Whether the last commit drew the outline (`BodySlot`), rather than a view or the line.
  const drewBody = useRef(false);
  const waitsToMount = useCallback((body: boolean) => !(drewBody.current && body), []);
  const [mount, setMount] = useState({ mounts: 0, preset, ready: true });
  if (mount.preset !== preset) {
    setMount({ mounts: mount.mounts, preset, ready: !waitsToMount(drawsBody) });
  }
  const mounting = mount.preset !== preset || !mount.ready;
  useLayoutEffect(() => {
    drewBody.current = !mounting && drawsBody;
  }, [drawsBody, mounting]);
  useEffect(() => {
    if (!mounting) return;
    return afterComponents(() => {
      follow(preset);
      flushSync(() =>
        setMount((last) =>
          last.preset === preset ? { mounts: last.mounts + 1, preset, ready: true } : last
        )
      );
    });
  }, [follow, mounting, preset]);
  return { mounting, mounts: mount.mounts, waitsToMount };
}

/**
 * Takes the presses of the page's view controls for the stage while it is drawn
 * (`useTakeViewPress`), by what its last commit drew (`drawn`). While the stage holds no press, a
 * press that turns on the view drawn, or one whose view the stage draws at once, as an outline
 * that stays (`waitsToMount`), draws no loading line and is not taken: the address alone changes,
 * as where no stage is drawn. Every other press is taken, and ends the press the stage held, but
 * two: a press of the view the held press turns on, which is that press's own, and a press back
 * to the address the page is at, which only ends the held press, since there is nowhere to move:
 * the stage draws that address's view again, mounted anew, as after any switch. Leaving the page
 * ends the press the stage holds.
 */
function useTakeViewPresses(drawn: {
  readonly following: string;
  readonly here: string;
  readonly preset: Preset;
  readonly views: ViewSlots;
  readonly waitsToMount: (drawsBody: boolean) => boolean;
}): void {
  const presses = useViewPresses();
  const last = useRef(drawn);
  useLayoutEffect(() => {
    last.current = drawn;
  });
  useLayoutEffect(() => {
    const take = (preset: Preset, to: string): boolean => {
      const { following, here, views, waitsToMount } = last.current;
      const held = presses.held();
      const live = held?.from === following ? held : undefined;
      if (live?.preset === preset) return true;
      if (
        live === undefined &&
        (preset === last.current.preset || !waitsToMount(views[preset] === undefined))
      ) {
        return false;
      }
      presses.set(
        to === here ? undefined : { from: following, handBack: takeRoutePress(), preset, to }
      );
      return true;
    };
    presses.take = take;
    return () => {
      if (presses.take === take) presses.take = undefined;
      presses.set(undefined);
    };
  }, [presses]);
}

/**
 * The move of the press of a view control that the stage took (`press`): it follows the
 * press's address and commits that with its effects, so the address and everything that reads it
 * change then, none of them in the press's own task. It first hands the press back to the browser
 * timings (`ViewPress`'s `handBack`), so the visit the move opens is timed from the press, as one
 * a press opens in its own handler is. The task that mounts the press's view makes the move
 * before that mount (`useViewMount`), handed the preset that task mounts; the reader's first act
 * since the press - a key, a press, a wheel, a touch (`READER_ACTS`) - makes it first, as the act
 * begins, so whatever the act reaches reads the press's address, as it would have had the press
 * moved at once: a chord pressed then toggles the view the press turned on (`useIssueKeymap.ts`),
 * and a press of another view's control leaves an entry of the history for each press. A press
 * an address followed since has ended moves nowhere, and the stage forgets it in the commit that
 * follows that address (`following`), so no later following takes it up again, as one of the
 * browser's own entries, which share one key (`useFollowing`), could.
 *
 * The reader's acts are watched from the press's own commit, as a following's are from the
 * following's (`FollowingReaderActsProvider`). The move starts the watch of the following it opens
 * (`acts`), and an act made since the press counts as one of that following, so the view mounted
 * after it keeps the reader's place (`ViewStage`, `useAddressActed`), as where the address itself
 * changed.
 */
function useFollowPress(
  following: string,
  press: ViewPress | undefined,
  acts: RefObject<AbortController | undefined>
): (preset: Preset) => void {
  const presses = useViewPresses();
  const navigate = useNavigate();
  const go = useRef(navigate);
  useLayoutEffect(() => {
    go.current = navigate;
  });
  useLayoutEffect(() => {
    const held = presses.held();
    if (held !== undefined && held.from !== following) presses.set(undefined);
  }, [following, presses]);
  const pressActs = useRef<AbortController | undefined>(undefined);
  const follow = useCallback(
    (preset: Preset) => {
      const held = presses.held();
      if (held?.preset !== preset) return;
      const acted = pressActs.current?.signal.aborted === true;
      held.handBack();
      flushSync(() => {
        presses.set(undefined);
        go.current(held.to);
      });
      if (acted) acts.current?.abort();
    },
    [acts, presses]
  );
  useLayoutEffect(() => {
    if (press === undefined) return;
    const { preset } = press;
    const watched = abortOnReaderAct(() => follow(preset));
    pressActs.current = watched;
    return () => watched.abort();
  }, [follow, press]);
  return follow;
}

/** What the stage hands the view it draws in place of the outline: the slot's own props, and
 *  how the view tells the stage whether its tree draws the node the address names. */
export interface ViewSlotProps extends SlotProps {
  /** The following's shared watch (`FollowingReaderActsProvider`); see the module doc of
   *  `components/focus-place.ts`. */
  readonly acts?: RefObject<AbortController | undefined>;
  /**
   * Tells the stage whether the view's tree draws the node the address names (`drawn`). The
   * stage takes the first call of each following of the address (`useFollowing`) that names a
   * node beside the view's own address and opens no document, and no other call, so a view may
   * call it on every render once its reads have settled, by the rule `StageSlot` gives. Given
   * true first, the stage keeps the view, with the focus on the view's tab stop or the row it
   * lands on; given false first, it draws the body in the view's place for the rest of that
   * following, as under a view whose part has not filled its slot, and the body lands on the node
   * or says in the outline's place that the issue holds none of it, with the focus.
   */
  readonly onAddressDrawn: (drawn: boolean) => void;
}

/** The slot each view draws in place of the outline, by preset. */
export type ViewSlots = Readonly<Record<Preset, ((props: ViewSlotProps) => ReactNode) | undefined>>;

/** The slot each view draws in place of the outline; none for Conversation, which is the
 *  outline itself. Dashboard draws in the outline's place as a view does
 *  (`view-dashboard.tsx`). */
export const VIEW_SLOTS: ViewSlots = {
  conversation: undefined,
  dashboard: ViewDashboardSlot,
  decisions: ViewDecisionsSlot,
  plan: ViewPlanSlot,
  spec: ViewSpecSlot,
  threads: ViewThreadsSlot,
  verification: ViewVerificationSlot,
};

/** Whether each slot's own part has filled it, by preset. */
export type SlotsFilled = Readonly<Record<Preset, boolean>>;

/** Whether each slot's own part has filled it: a view whose part has not draws nothing, and an
 *  address naming a node beside it draws the outline (`StageSlot`). Each view's part sets its
 *  entry here when it fills its slot; from then the address is that view's, which is to land on
 *  its tab stop or the row its tree draws for the node, and to tell the stage where it draws none
 *  (`ViewSlotProps.onAddressDrawn`): the stage then draws the outline in the view's place. */
export const SLOT_FILLED: SlotsFilled = {
  conversation: true,
  dashboard: true,
  decisions: true,
  plan: true,
  spec: true,
  threads: true,
  verification: true,
};

/** A slot's tree itself, which holds the focus only where it has no row to give it to. */
const SLOT_TREE = '[role="tree"]';

/**
 * One view, drawn where the outline is, which takes the keyboard focus on its tree's tab-stop
 * row once that row is drawn, where the tester found the focus left on the page's body: a page
 * opened at a view's address, or a view turned on while the focus was on the outline it
 * replaced, leaves the focus on the view and never on the page's body. A view whose read failed
 * draws that read's Retry (`FailedReadLine`) and no row, which left the focus on the body all the
 * same, so there the Retry takes it. The focus is taken only while nothing holds it - on the
 * page itself, or on an element that holds the stage, as the app's main element does when a
 * view's address is opened from another page - so a reader who pressed a control keeps it there,
 * and once it is taken this does nothing more for that view until the view's tree itself takes
 * the focus.
 *
 * The chord that opens a view (`t` then the view's key) reaches the stage through the view's
 * tree: where the tree draws no tab-stop row the chord focuses the tree itself (`reachPart`,
 * `useIssueKeymap.ts`), from wherever the focus was, in the first frame that finds the tree
 * drawn. A view a switch opens mounts in a task that runs this stage's effect too
 * (`useViewMount`), so that frame comes after the stage's take and its watch of the tree. A tree
 * with no row holds nothing to act on, and Tab from it never reaches the Retry over it, so a
 * focus on the tree itself from outside the view is taken as held by nothing: the stage gives it
 * to a failed read's Retry, or to the tab-stop row, now or once the view draws one. A focus the
 * reader moves onto the tree from inside the view - from its Retry, or a screen reader's cursor -
 * rests there, except in the frame the stage placed the focus itself, which is the chord's own
 * focus of the tree. Where rows are drawn a focus on the tree stays there, since a press on what
 * the tree draws outside its rows focuses the tree and moves no row's focus.
 *
 * Where the address names no node, the focus the stage takes is given unplaced
 * (`focusUnplaced`): while the row holds it and part of the row stands in the band the page
 * places content in, the row keeps its place, until the reader's first act, the focus leaving
 * it or the view leaving the page, as the outline's first row keeps its own (`IssueTree.tsx`'s
 * `openingRow`); a row the focus finds wholly off the screen is still brought on it. The row's
 * body opens with the focus, and the
 * page's rule for placing a focused row would scroll the page down as the view opens, which
 * condenses its header. Where the address names a node (`named`), the
 * tab-stop row the focus goes to is that node's where the view draws it (`SpecFilterBody.tsx`,
 * `PlanFilterBody.tsx`), which the view's landing brings on screen, so its focus is placed as
 * every row's is; and a take the tree's focus started again brings what it focuses on screen.
 *
 * A failed read's line that leaves the page with the focus in it gives the focus back as every
 * stage's box does (`StageBox`), and the view draws its own measure. The stage draws one for each
 * view, keyed on it, so a view turned on is a new one, which takes the focus once.
 */
export function ViewStage({
  acts: followingActs,
  box: given,
  children,
  named = false,
  onRetry,
}: {
  /** The original following's permission for the opening take; see the module doc of
   *  `components/focus-place.ts`. A later tree-focus take is its own request. */
  acts?: RefObject<AbortController | undefined>;
  /** The box's element, for a caller that reads it too (`StageSlot`); else the stage's own. */
  box?: RefObject<HTMLDivElement | null>;
  children: ReactNode;
  /** Whether the address names a node, which the view lands on (`IssueAddress.target`); a view
   *  drawn without the stage's address opens on none. */
  named?: boolean;
  /** Starts the owning stage's explicit Retry hand-off across a slot replacement. */
  onRetry?: () => void;
}): ReactNode {
  const own = useRef<HTMLDivElement>(null);
  const box = given ?? own;
  // Read as the take places the focus and not as a cause of taking it, which the stage does once
  // for the view, so an address that names a node by then is read as it stands.
  const naming = useRef(named);
  naming.current = named;
  const watchFocus = useDelayedFocus();
  useEffect(() => {
    const stage = box.current;
    if (stage === null) return;
    // Whether the focus placed is brought on screen too: once a focus on the tree itself started
    // the take again, as the chord's does, which scrolls the tree to the screen's top.
    let bring = false;
    // What the take gave the focus to, until the next frame. The chord that opens a view
    // focuses the tree in the first frame after the task that mounts it (`reachPart`,
    // `useViewMount`), so where the view draws its Retry at once the stage has already given the
    // Retry the focus in that task, and the chord's focus on the tree comes from that Retry: in
    // that frame it is the chord's, and the take runs again. No reader moves that fast, so after
    // that frame a focus moved off the Retry onto the tree is the reader's.
    let placed: Element | null = null;
    // The frames that end `placed`, which go with the stage: one left to run after the view is
    // gone would focus what the take placed the focus on, off the page.
    const ending = new Set<number>();
    // Each take ends at the reader's next act, including its deferred placement and scroll;
    // see the module doc of `components/focus-place.ts`.
    let acts: AbortController;
    let following: AbortSignal | undefined;
    // What holds the focus the take gave unplaced (`focusUnplaced`), which the next placing and
    // the stage leaving the page end.
    let unplaced: AbortController | undefined;
    // Puts the focus on `to`, and brings it on screen too once `bring`; unplaced where the
    // address names no node.
    const place = (to: HTMLElement): void => {
      const signal = acts.signal;
      if (signal.aborted) return;
      unplaced?.abort();
      unplaced = undefined;
      if (bring || naming.current) {
        focusForFollowing(following ?? signal, to, { preventScroll: true });
      } else {
        unplaced = focusUnplaced(to, following ?? signal);
      }
      if (bring) {
        requestAnimationFrame(() => {
          if (!signal.aborted && document.activeElement === to) bringOnScreen(to);
        });
      }
    };
    // True once the focus is placed, or once something other than the view's tree holds it.
    // Nothing holds it on the page itself, or on an element that holds the stage
    // (`focusIsLoose`): the app focuses its main element at each page change but the first
    // (`app.tsx`). A view that draws its row or Retry in a later commit than the page change
    // finds the focus there. One that draws them in the commit the page mounts in - its reads
    // cached, as on Back to its address - places the focus first, and the app then moves it to
    // its main element, since React runs a child's effects before its parent's. So the frame
    // that ends `placed` takes the focus again where nothing holds it then (which the element
    // placed no longer does), as the outline's opening waits a frame for its first row; a focus
    // the reader or a script put elsewhere in that frame stays.
    const take = (): boolean => {
      const signal = acts.signal;
      if (signal.aborted) return true;
      const active = document.activeElement;
      const onTree = active?.matches(SLOT_TREE) === true && stage.contains(active);
      if (!focusIsLoose(stage) && !onTree) return true;
      const to =
        stage.querySelector<HTMLElement>(TAB_STOP_ROW) ??
        stage.querySelector<HTMLElement>(FAILED_READ_RETRY);
      if (to === null) return false;
      place(to);
      placed = to;
      const frame = requestAnimationFrame(() => {
        ending.delete(frame);
        placed = null;
        if (!signal.aborted && focusIsLoose(stage)) place(to);
      });
      ending.add(frame);
      return true;
    };
    // A view draws its tree once its reads have answered, a frame or several after it mounts.
    const drawn = new MutationObserver(() => {
      if (take()) drawn.disconnect();
    });
    const watch = (original?: AbortSignal) => {
      drawn.disconnect();
      following = original;
      acts = watchFocus(isPageMainFocus, original);
      acts.signal.addEventListener("abort", () => drawn.disconnect(), { once: true });
      if (!take()) drawn.observe(stage, { childList: true, subtree: true });
    };
    watch(followingActs?.current?.signal);
    // A focus on the tree itself, where it draws no tab-stop row, starts the take again,
    // whatever held the focus before outside the view: the chord's, or the stage's own once a
    // line left. A focus that moves onto the tree from inside the view - from its Retry, or a
    // screen reader's cursor - is the reader's, and rests there, but for one from what the take
    // focused in the frame it did so (`placed`).
    const treeFocused = (event: FocusEvent) => {
      const target = event.target;
      if (!(target instanceof Element) || !target.matches(SLOT_TREE)) return;
      const from = event.relatedTarget;
      if (from instanceof Node && from !== placed && stage.contains(from)) return;
      if (stage.querySelector(TAB_STOP_ROW) !== null) return;
      bring = true;
      watch();
    };
    stage.addEventListener("focusin", treeFocused);
    return () => {
      drawn.disconnect();
      acts.abort();
      stage.removeEventListener("focusin", treeFocused);
      for (const frame of ending) cancelAnimationFrame(frame);
      unplaced?.abort();
    };
  }, [box, followingActs, watchFocus]);
  return (
    <StageBox box={box} onRetry={onRetry}>
      {children}
    </StageBox>
  );
}

/**
 * What the stage draws a slot in, the outline or a view: a box that adds none
 * (`display: contents`), a place to look for the slot's tree, which draws its own measure. A
 * failed read's line drawn in it that leaves the page with the focus in it says so
 * (`FailedLineLeaves`), and the focus goes to the next failed read's Retry, to the tree's
 * tab-stop row, or to the tree itself, in that order, without scrolling. If something else
 * took the focus in the render the line left in, it stays there. Otherwise the browser has moved
 * the focus to the page's body, where nothing says where the reader was.
 */
function StageBox({
  box: given,
  children,
  onRetry,
}: {
  /** The box's element, for a caller that reads it too (`ViewStage`): the box keeps a ref of its
   *  own where none is given. */
  box?: RefObject<HTMLDivElement | null>;
  children: ReactNode;
  onRetry?: () => void;
}): ReactNode {
  const own = useRef<HTMLDivElement>(null);
  const box = given ?? own;
  const retryPressed = useCallback(
    (event: MouseEvent<HTMLDivElement>) => {
      const control =
        event.target instanceof Element ? event.target.closest(FAILED_READ_RETRY) : null;
      if (
        control !== null &&
        control.getAttribute("aria-busy") !== "true" &&
        (control.contains(document.activeElement) || focusIsLoose(control))
      ) {
        onRetry?.();
      }
    },
    [onRetry]
  );
  // The line calls this while React takes it off the page, before what replaces it is drawn: the
  // focus is placed once that render is on the page.
  const lineLeaves = useCallback(() => {
    queueMicrotask(() => {
      const stage = box.current;
      if (stage === null || !focusOnDocument()) return;
      const to =
        stage.querySelector<HTMLElement>(FAILED_READ_RETRY) ??
        stage.querySelector<HTMLElement>(TAB_STOP_ROW) ??
        stage.querySelector<HTMLElement>(SLOT_TREE);
      to?.focus({ preventScroll: true });
    });
  }, [box]);
  return (
    <FailedLineLeaves.Provider value={lineLeaves}>
      <div
        className="contents"
        onClickCapture={onRetry === undefined ? undefined : retryPressed}
        ref={box}
      >
        {children}
      </div>
    </FailedLineLeaves.Provider>
  );
}

/**
 * The box the stage draws its slot in, which adds none (`display: contents`). While `kept` - a
 * switch's destination waits to mount (`useViewMount`) - the slot drawn last stays mounted in
 * it, hidden and drawn no more, and the mount's commit takes the box away with that slot, since
 * the stage keys each box on its mount: the click's commit leaves the slot's unmount - its
 * effects' cleanups, the reads its rows watch, its elements - to the mount's task.
 *
 * The box carries `hidden` while kept, so the slot is not drawn, is in no accessibility tree and
 * takes no focus, and every reader of the page that passes over what stands under `[hidden]`
 * passes over it: the chord's search for the view's tree (`reachPart`, `useIssueKeymap.ts`), the
 * focus hand-offs (`focus-place.ts`) and the browser rows. A Suspense boundary holds the slot:
 * its child suspends while kept (`HeldWhileKept`), and React then hides what the boundary drew
 * and renders none of it again, so no row of the kept slot reads the new address, and the answer
 * of a read it watches draws nothing, until it goes. Hiding it runs its layout effects' cleanups
 * in the click's commit; its passive effects run theirs in the mount's task.
 * Nothing else under the boundary suspends: Dashboard holds its lazy part in a boundary of its
 * own (`view-dashboard.tsx`).
 *
 * A focus inside the slot as it is kept is blurred in the same commit (`blurForKeptSlot`), moving
 * DOM focus to `document.body` synchronously. Left on the hidden element until the browser moves
 * it, the focus would take the reader's keys meanwhile, and a hold that keeps a focused row on
 * screen as the page grows (`holdOnScreen`, `hold-where-it-stands.ts`) would read the row as still
 * focused and scroll the page to a box that is no longer drawn. `useReleaseFocus` and Dashboard's
 * `AskItem` read `isBlurringKeptSlot()` to ignore that blur while native `focusout` listeners still hear it.
 *
 * The hold needs the switch to commit as a discrete or a default update. Inside a transition
 * (`startTransition`, which React Router 6's `v7_startTransition` and React Router 7 wrap every
 * navigation in) React keeps the screen a Suspense boundary already shows until the thrown
 * promise settles, and `HeldWhileKept`'s never does: such a switch would never commit, and the
 * address would change while the view row, the loading line and the view left stayed as they
 * were. The press's move needs a navigation that is no transition too (`useFollowPress`):
 * `flushSync` commits the end of the press at once but not a navigation in a transition, so that
 * commit would end the press while the address is still the one the press left, the view row and
 * the stage would go back to the view left, the stage would mount that view again behind its
 * loading line (`useViewMount`), and it would switch to the press's view only once the transition
 * committed.
 */
function KeptSlot({ children, kept }: { children: ReactNode; kept: boolean }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const focused = document.activeElement;
    if (kept && focused instanceof HTMLElement && box.current?.contains(focused) === true) {
      blurForKeptSlot(focused);
    }
  }, [kept]);
  return (
    <div className="contents" hidden={kept} ref={box}>
      <Suspense fallback={null}>
        <HeldWhileKept kept={kept}>{children}</HeldWhileKept>
      </Suspense>
    </div>
  );
}

/** Draws `children`, and while `kept` suspends instead, on a promise that never settles, made
 *  once for each box, so React's wait on it goes with the box. It throws the promise rather than
 *  handing it to `use`: a unit test's `act` waits for a promise `use` suspends on to settle, and
 *  this one never does. A kept box never draws again, since the next mount draws in a new box. */
function HeldWhileKept({ children, kept }: { children: ReactNode; kept: boolean }): ReactNode {
  const [never] = useState(neverSettling);
  if (kept) throw never;
  return children;
}

/** A promise that never settles (`HeldWhileKept`). */
function neverSettling(): Promise<never> {
  return new Promise<never>(() => {});
}
