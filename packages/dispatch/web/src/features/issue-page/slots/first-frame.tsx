import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useState,
  useSyncExternalStore,
} from "react";

import { whoAmIQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useReadsSettled } from "../outline-reads";
import { NamesSettledContext } from "../useIssueTree";

/**
 * The page's one gate for the frame in which a view and its view row first draw (design part 5,
 * "A count that comes after the first paint"). Under Conversation and the four filters the view
 * row draws its controls, with their counts, in the frame in which the view's rows first draw,
 * and until then both stand empty: the row's line holds no control (`slots/view-row.tsx`), the
 * Contents pane holds none of its content and the sheet has no control to open it by
 * (`contents-frame.tsx`; the pane's box, its width and its border, stands from the first paint,
 * so the gate's opening moves no box of the page's frame), and the view draws no row
 * (each view's slot: `view-spec.tsx`, `view-plan.tsx`, `view-verification.tsx`,
 * `view-decisions.tsx` and, for Conversation, `body.tsx`). All of them wait on this one answer,
 * so none draws before another: a view whose body draws from fewer reads than the tree holds
 * (Spec's and Plan's) would otherwise draw its rows frames before the row drew its controls.
 *
 * The answer is computed once, for the page (`ProvidersSlot` draws `FirstFrameGate`), and read
 * by every slot that waits on it through one context (`useFirstFrame`). Each of them computing
 * it from its own reads and its own login observer, as the row and each view did, let the two
 * open in different commits: two observers of one read each tell their component in their own
 * time, a view mounted after the row had opened started from the reads as they stood then (a
 * read that failed and is asked again as the view mounts holds nothing for as long as it runs),
 * and a latch held in each component opens when that component first sees the answer. One
 * value above them all changes in one render, so everything that reads it draws in one commit.
 *
 * The gate is open once the tree's reads have answered or failed (`useReadsSettled`), the
 * reader's login has (it marks the decisions that wait for review), the names have, under every
 * filter, and the page's typeface has arrived or its bound has passed (below). The names are the
 * batched names read and the one more that names what a typed block's words cite (`useIssueTree`):
 * the answer of either builds the whole tree again with the names in it, and every row with it, and
 * the spec's summary node holds the reading In short's sentences are drawn from only once the first
 * has answered. Opened before them, the page drew its rows with each reference's address, then drew
 * every row again, one synchronous render of all of them, when the names came, 3 to 5 s later on a
 * conversation of 1161 rows, with In short's sentences pushing the first row down as they came.
 *
 * The typeface: a face that swaps in after the frame changes the width of every word the row and
 * the rows drew, so the gate waits for it, but only until 2 s after the navigation's start
 * (`TYPEFACE_BOUND_MS`, read on `performance.now()`, which counts from `performance.timeOrigin`),
 * whichever comes first; a face whose file failed counts as arrived. One timer for the whole
 * document tells the gate at the bound. Root R43 asks for the first screen within 2.5 s of the
 * navigation's start, which a wait with no bound breaks on any slow network - with the file held
 * 15 s, the page drew no control and no row until 16.4 s, where `main` drew both at 0.95 s - and
 * which the browser's own block period of about 3 s would break too; 2 s leaves the frame its
 * time inside R43. On a normal load the face comes before the tree's reads, so the frame draws in
 * it and nothing moves. Past the bound the frame draws in the fallback face and the face replaces
 * it when it arrives, as `main` does with `font-display: swap` (`styles.css`): the view row's
 * controls and the lines cut to their boxes then move once, a change of face and not of what the
 * view reads (the architect's ruling,
 * dispatch://INFRA-6968/comment/bb279c52-6355-471d-9c3b-2e3e26af0822). What measures words in
 * script measures them again on the document's `loadingdone`, so the late face leaves no word cut
 * wrongly: the view row's fit (`IssuePresets.tsx`'s `useGivingWay`) and the cut lines
 * (`one-line.ts`'s `useOneLineBox`). A page opened after the bound, such as a move to an issue
 * inside the app, waits for no face.
 *
 * The gate builds no tree. The names read is asked under the set of addresses the tree holds,
 * which only a tree can say, so a caller of `useIssueTree` - the view row, a view, the foot, each
 * of which builds the tree its own rows are drawn from - tells the gate when the names have
 * settled (`NamesSettledContext`), and the gate asks the reads' own states for the rest. The
 * gate itself calling `useOutlineReads` built one whole tree more on each read's answer, to read
 * three flags.
 *
 * Once it is open it stays open for as long as the page of the issue is drawn: a failed read
 * that its Retry asks again, or a view turned on while a read asks again as it mounts, puts no
 * control and no row away and holds none back.
 */
const FirstFrameContext = createContext<boolean | undefined>(undefined);

/** Hands `value`, the page's first frame, to every slot below it that waits on it. The page
 *  draws it through `FirstFrameGate`; a test that draws a slot alone gives its own answer here. */
export function FirstFrameProvider({
  children,
  value,
}: {
  readonly children: ReactNode;
  readonly value: boolean;
}): ReactNode {
  return <FirstFrameContext.Provider value={value}>{children}</FirstFrameContext.Provider>;
}

/** Computes the page's first frame for `issue` (`useFirstFrameGate`) and hands it to everything
 *  below it (`ProvidersSlot`), with the call a tree tells the gate by that its names have
 *  settled. */
export function FirstFrameGate({
  children,
  issue,
}: {
  readonly children: ReactNode;
  readonly issue: IssueDetails;
}): ReactNode {
  const { open, tellNamesSettled } = useFirstFrameGate(issue);
  return (
    <NamesSettledContext.Provider value={tellNamesSettled}>
      <FirstFrameProvider value={open}>{children}</FirstFrameProvider>
    </NamesSettledContext.Provider>
  );
}

/** Whether the page's first frame has come: the one answer the view row and the views draw on
 *  (`FirstFrameGate`). */
export function useFirstFrame(): boolean {
  const open = useContext(FirstFrameContext);
  if (open === undefined) {
    throw new Error("the first frame is read below the page's providers (`ProvidersSlot`)");
  }
  return open;
}

/** The page's first frame, from the issue's reads, whose states it reads without building a
 *  tree, and what a tree tells it of the names. */
function useFirstFrameGate(issue: IssueDetails): {
  readonly open: boolean;
  readonly tellNamesSettled: () => void;
} {
  const readsSettled = useReadsSettled(issue);
  const login = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const typeface = useTypefaceArrived();
  // A tree tells the gate in the layout phase of the commit that holds the names, which draws
  // the gate open in the render after it, before the browser paints.
  const [told, setTold] = useState(false);
  const tellNamesSettled = useCallback(() => setTold(true), []);
  const answered = readsSettled && !login.isPending && told;
  return { open: useOnceTrue(answered && typeface), tellNamesSettled };
}

/** Whether `now` has been true in this render or an earlier one of the component that asks: once
 *  it is, it stays. */
export function useOnceTrue(now: boolean): boolean {
  const [was, setWas] = useState(now);
  if (now && !was) setWas(true);
  return now || was;
}

/** The family of the page's own typeface (`styles.css`'s `@font-face`). */
const PAGE_TYPEFACE = "Dispatch Inter";

/** How long after the navigation's start the first frame waits for the typeface at most, in ms of
 *  `performance.now()`, which counts from the navigation's start (`performance.timeOrigin`). */
const TYPEFACE_BOUND_MS = 2_000;

/** Whether the gate takes the typeface as arrived: it has loaded or failed to, or the bound has
 *  passed, whichever came first. A document that has no font set has the face already. Once true
 *  it stays true. */
let arrived = false;
/** Whether the face has been asked for and the bound's timer set: by the first listener. */
let asked = false;
/** The ask in force, which the face's answer or the bound's timer settles, the first of them: a
 *  settle of an ask that has settled, or that `resetTypefaceWait` forgot, does nothing. */
let ask = 0;
/** The one timer that tells the listeners at the bound. */
let bound: ReturnType<typeof setTimeout> | undefined;
const heard = new Set<() => void>();

function fontSet(): FontFaceSet | undefined {
  return typeof document !== "undefined" && "fonts" in document ? document.fonts : undefined;
}

function typefaceArrived(): boolean {
  arrived ||= typeof fontSet()?.load !== "function" || performance.now() >= TYPEFACE_BOUND_MS;
  return arrived;
}

/** Asks for the face the first time anyone listens, by its family (`document.fonts.load`), so a
 *  page that draws no text in it yet does not wait for ever, and sets the one timer of the bound;
 *  the first of the two to come tells every listener at once. */
function listenForTypeface(notify: () => void): () => void {
  heard.add(notify);
  if (!typefaceArrived() && !asked) {
    asked = true;
    const settling = ask;
    const settle = () => {
      if (settling !== ask) return;
      ask += 1;
      clearTimeout(bound);
      bound = undefined;
      arrived = true;
      for (const hear of heard) hear();
    };
    fontSet()?.load(`1em "${PAGE_TYPEFACE}"`).then(settle, settle);
    bound = setTimeout(settle, TYPEFACE_BOUND_MS - performance.now());
  }
  return () => {
    heard.delete(notify);
  };
}

/** Whether the gate takes the page's typeface as arrived (`typefaceArrived`): one answer for the
 *  whole document. */
function useTypefaceArrived(): boolean {
  return useSyncExternalStore(listenForTypeface, typefaceArrived, () => true);
}

/** Forgets the typeface's answer and stops the bound's timer, for a unit test that gives the
 *  document a font set and a clock of its own: the answer is the document's and outlives any page
 *  drawn, and the late answer of a font set an earlier test gave settles nothing. */
export function resetTypefaceWait(): void {
  ask += 1;
  clearTimeout(bound);
  bound = undefined;
  arrived = false;
  asked = false;
}
