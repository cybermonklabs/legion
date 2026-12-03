import { useQuery } from "@tanstack/react-query";
import { createContext, useContext, useState, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { EVENT_FRESH } from "../../refs/reference-target";
import { issueAddress } from "../issue-address";
import { useOutlineReads } from "../outline-reads";
import type { SlotProps } from "../slot-props";

/**
 * The page's one gate for the frame in which a view and its view row first draw (design part 5,
 * "A count that comes after the first paint"). Under Conversation and the four filters the view
 * row draws its controls, with their counts, in the frame in which the view's rows first draw,
 * and until then both stand empty: the row's line holds no control (`slots/view-row.tsx`) and the
 * view draws no row (each view's slot: `view-spec.tsx`, `view-plan.tsx`, `view-verification.tsx`,
 * `view-decisions.tsx` and, for Conversation, `body.tsx`). Both wait on this one answer, so
 * neither draws before the other: a view whose body draws from fewer reads than the tree holds
 * (Spec's and Plan's) would otherwise draw its rows frames before the row drew its controls.
 *
 * The answer is computed once, for the page (`ProvidersSlot` calls `useFirstFrameGate`), and read
 * by every slot that waits on it through one context (`useFirstFrame`). Each of them computing
 * it from its own reads and its own login observer, as the row and each view did, let the two
 * open in different commits: two observers of one read each tell their component in their own
 * time, a view mounted after the row had opened started from the reads as they stood then (a
 * read that failed and is asked again as the view mounts holds nothing for as long as it runs),
 * and a latch held in each component opens when that component first sees the answer. One
 * value above them all changes in one render, so everything that reads it draws in one commit.
 *
 * The gate is open once the tree's reads have answered or failed (`readsSettled`), the reader's
 * login has (it marks the decisions that wait for review), the names have where `?q=` stands
 * (they supply the words of plan tasks and callouts, so a count under a words filter reads them),
 * and the page's typeface has arrived, since a face that swaps in later changes the width of
 * every word the row and the rows drew. Once it is open it stays open for as long as the page of
 * the issue is drawn: a failed read that its Retry asks again, or a view turned on while a read
 * asks again as it mounts, puts no control and no row away and holds none back.
 */
const FirstFrameContext = createContext<boolean | undefined>(undefined);

/** Hands `open`, the page's first frame (`useFirstFrameGate`), to every slot below it that waits
 *  on it (`ProvidersSlot`). A test that draws a slot alone gives its own answer here. */
export const FirstFrameProvider = FirstFrameContext.Provider;

/** Whether the page's first frame has come: the one answer the view row and the views draw on
 *  (`useFirstFrameGate`). */
export function useFirstFrame(): boolean {
  const open = useContext(FirstFrameContext);
  if (open === undefined) {
    throw new Error("the first frame is read below the page's providers (`ProvidersSlot`)");
  }
  return open;
}

/** The page's first frame, computed once for the page from the issue's reads (`ProvidersSlot`,
 *  the only caller). */
export function useFirstFrameGate({ issue, route }: SlotProps): boolean {
  const { hash, search } = useLocation();
  const filter = issueAddress(route, search, hash, primarySpec(issue)?.slug).filter;
  const reads = useOutlineReads(issue);
  const login = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const typeface = useTypefaceArrived();
  const answered =
    reads.readsSettled &&
    !login.isPending &&
    // A names read that failed leaves no names to wait for.
    (reads.namesHeld || reads.names.length > 0 || filter === "");
  return useOnceTrue(answered && typeface);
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
