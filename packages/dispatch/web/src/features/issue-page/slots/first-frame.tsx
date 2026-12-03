import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  startTransition,
  useCallback,
  useContext,
  useLayoutEffect,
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
 * filter, and the page's typeface has arrived, since a face that swaps in later changes the
 * width of every word the row and the rows drew. The names are the batched names read and the
 * one more that names what a typed block's words cite (`useIssueTree`): the answer of either
 * builds the whole tree again with the names in it, and every row with it, and the spec's summary
 * node holds the reading In short's sentences are drawn from only once the first has answered.
 * Opened before them, the page drew its rows with each reference's address, then drew every row
 * again, one synchronous render of all of them, when the names came, 3 to 5 s later on a
 * conversation of 1161 rows, with In short's sentences pushing the first row down as they came.
 *
 * The gate builds no tree. The names read is asked under the set of addresses the tree holds,
 * which only a tree can say, so a caller of `useIssueTree` - the view row, a view, the foot, each
 * of which builds the tree its own rows are drawn from - tells the gate when the names have
 * settled (`NamesSettledContext`), and the gate asks the reads' own states for the rest. The
 * gate itself calling `useOutlineReads` built one whole tree more on each read's answer, to read
 * three flags.
 *
 * The gate opens in a transition (`useOpenInTransition`), not in the render that finds its inputs
 * complete. The commit that opens it draws every row of the page below it, and drawn in one
 * synchronous render that is a task of 3 s on a conversation of 1161 rows and of over 15 s on the
 * views seed in a Job of two CPUs, in which a key or a read of the page gets no answer. React
 * draws a transition in slices, yields to the browser between them and still commits once, so
 * everything that reads the gate turns true in that one commit, as it did, and until it the page
 * holds what it holds before the gate: the view row's line, and no row.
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
  // the gate's inputs complete in the render after it, before the browser paints. The layout phase
  // of that render's commit begins the transition that opens the gate (`useOpenInTransition`).
  const [told, setTold] = useState(false);
  const tellNamesSettled = useCallback(() => setTold(true), []);
  const answered = readsSettled && !login.isPending && told && typeface;
  return { open: useOpenInTransition(answered), tellNamesSettled };
}

/** Whether `answered` has held in this render or an earlier one of the component that asks: the
 *  first time it does, the answer turns true inside a transition (see the gate's note above), and
 *  once it has, it stays.
 *
 *  An urgent update that comes while the transition draws - a read's live answer - puts the
 *  slices drawn so far away and draws the page as it stands, the gate still shut, in a commit of
 *  its own. The transition's update stays queued in the gate's state, so React draws it again
 *  after that commit, on top of what the update changed, and the gate opens in one commit then.
 *  An update cannot keep it shut: React draws a transition that has waited 5 s in one piece,
 *  without yielding. The transition begun when `answered` first held is not taken back if
 *  `answered` stops holding before it commits, as a gate that is open stays open. */
function useOpenInTransition(answered: boolean): boolean {
  const [open, setOpen] = useState(false);
  useLayoutEffect(() => {
    if (answered && !open) startTransition(() => setOpen(true));
  }, [answered, open]);
  return open;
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

/** Whether the typeface has arrived, or failed to; undefined until it is asked for. A document
 *  that has no font set has the face already. */
let arrived: boolean | undefined;
let asked = false;
const heard = new Set<() => void>();

function fontSet(): FontFaceSet | undefined {
  return typeof document !== "undefined" && "fonts" in document ? document.fonts : undefined;
}

function typefaceArrived(): boolean {
  arrived ??= typeof fontSet()?.load !== "function";
  return arrived;
}

/** Asks for the face the first time anyone listens, by its family (`document.fonts.load`), so a
 *  page that draws no text in it yet does not wait for ever, and tells every listener at once. */
function listenForTypeface(notify: () => void): () => void {
  heard.add(notify);
  if (!typefaceArrived() && !asked) {
    asked = true;
    const settle = () => {
      arrived = true;
      for (const hear of heard) hear();
    };
    fontSet()?.load(`1em "${PAGE_TYPEFACE}"`).then(settle, settle);
  }
  return () => {
    heard.delete(notify);
  };
}

/** Whether the page's typeface has arrived: one answer for the whole document. */
function useTypefaceArrived(): boolean {
  return useSyncExternalStore(listenForTypeface, typefaceArrived, () => true);
}
