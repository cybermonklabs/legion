import { useQuery } from "@tanstack/react-query";
import { useState, useSyncExternalStore } from "react";

import { whoAmIQuery } from "../../../api/queries";
import { EVENT_FRESH } from "../../refs/reference-target";
import type { OutlineReads } from "../outline-reads";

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
 * The gate is open once the tree's reads have answered or failed (`readsSettled`), the reader's
 * login has (it marks the decisions that wait for review), the names have where `?q=` stands
 * (they supply the words of plan tasks and callouts, so a count under a words filter reads them),
 * and the page's typeface has arrived, since a face that swaps in later changes the width of
 * every word the row and the rows drew. Once it is open it stays open for as long as the slot
 * that asked is drawn: a failed read that its Retry asks again puts no control and no row away.
 */
export function useFirstFrame(
  reads: Pick<OutlineReads, "names" | "namesHeld" | "readsSettled">,
  filter: string
): boolean {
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

/**
 * Whether the page's typeface has arrived. One answer for the whole document, so the view row and
 * the view, which both ask, read it change in the same commit and draw in the same frame.
 */
function useTypefaceArrived(): boolean {
  return useSyncExternalStore(listenForTypeface, typefaceArrived, () => true);
}
