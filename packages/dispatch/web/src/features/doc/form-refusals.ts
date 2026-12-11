import type { QueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useState, useSyncExternalStore } from "react";

import type { ApiError } from "../../api/client";
import type { Artifact, ArtifactApproval, AskApproval, AskApprovalDocument } from "../../api/types";
import {
  focusOnHeldControlLanding,
  pressOfWrite,
  type WritePress,
} from "../../components/focus-place";
import { keyedListeners } from "../../lib/keyed-listeners";
import { focusIsLoose, watchFocusLeaving } from "../shell/roving";

/**
 * Dispatch's refusal of a person's Approve for the form of The Spec (`SPEC_FORM`), kept by the
 * approval request it refused, under the request's own key (`requestRefusalKey`, its ask). The
 * header (`ApprovalChip`) of each document awaiting an answer to that request, the reading
 * column's approval controls (`inbox/ApprovalRequestReview.tsx`), and each ask body's answer form
 * (`inbox/useAskAnswerForm.ts`) keep and read refusals there. The reading column shows the
 * refusal only if its header chip reads a different key. An ask body has two hosts: an ask's
 * card (`inbox/AskCard.tsx`) and Dashboard's tab (`dashboard/DashboardAskBody.tsx`). So a refusal
 * of a press in one place shows in each place that shows the request, and in no place that shows
 * another request. A header's Approve with no request open is kept for its document alone
 * (`approvalRefusalKey`).
 *
 * A refusal belongs to that request, not to the ask body or the header that shows it, for the
 * reason an unsent answer belongs to its ask (`inbox/answer-drafts.ts`): a host can draw its ask
 * body again while the answer is out. The issue page's Needs you does that every time, because
 * the answer takes the ask's row out of the Inbox read and the refusal puts it back. The ask body
 * drawn again reads the refusal here, and with it picks Request changes and takes the focus that
 * the press owes. Each surface that shows the request shows its refusal, only one gives the focus
 * (`takeFormRefusalFocus`), and only one ask body puts the reason in the request's draft
 * (`takeFormRefusalReason`).
 *
 * Each refusal holds the versions it judged, one for each document the request names
 * (`requestVersions`), and a read for other versions finds none, since the findings are of the
 * texts those versions hold: a new version of any document of the request hides it. The next
 * press of the same request, or an answer that Dispatch records, lets the refusal go.
 */
interface FormRefusal {
  readonly error: ApiError;
  readonly press: FormRefusalPress;
  /** Whether the press it answers still owes the focus to a surface that shows it: the press's
   *  `byReader` when the refusal is kept (`setFormRefusal`), and false once a surface answers it
   *  (`takeFormRefusalFocus`). */
  focusOwed: boolean;
  /** Whether the reason it carries is still to go in the request's draft: true until an ask body
   *  puts it there (`takeFormRefusalReason`). */
  reasonOwed: boolean;
}

/** The key of the refusal of the approval request `askId`, which each ask body of the request and
 *  the header of each document it names share. */
export function requestRefusalKey(askId: string): string {
  return `ask:${askId}`;
}

/** The key the header of the document `artifactId` keeps a refusal under: its open request's
 *  (`requestRefusalKey`) while that request awaits an answer, or else the document's own. With no
 *  request open, `approval.ask_id` names the request of the latest review, which is answered, and
 *  a refusal kept under it would show on that request's completed card. */
function approvalRefusalKey(
  approval: Pick<ArtifactApproval, "ask_id" | "state"> | undefined,
  artifactId: string
): string {
  return approval?.state === "awaiting" && approval.ask_id !== undefined
    ? requestRefusalKey(approval.ask_id)
    : `artifact:${artifactId}`;
}

/** A document an approval request names, at the version the request names. */
interface RequestDocument {
  readonly artifact_id: string;
  readonly version: number;
}

/** The versions a refusal judged, written once for comparison: each document of the request at
 *  its version, or `single` alone when the read lists no documents, as a request of one document
 *  reads; undefined when no version is known. */
export function requestVersions(
  documents: readonly RequestDocument[] | null | undefined,
  single: { readonly artifact_id: string; readonly version: number | undefined }
): string | undefined {
  if (documents !== null && documents !== undefined && documents.length > 0) {
    return documents
      .map(({ artifact_id, version }) => `${artifact_id}@${version}`)
      .sort()
      .join(",");
  }
  return single.version === undefined ? undefined : `${single.artifact_id}@${single.version}`;
}

/** The key and versions that the document's chip reads for a form refusal. */
export function approvalRefusalRead(artifact: Artifact): {
  readonly key: string;
  readonly versions: string | undefined;
} {
  const { approval, id } = artifact;
  return {
    key: approvalRefusalKey(approval, id),
    versions: requestVersions(approval?.documents, {
      artifact_id: id,
      version: approval?.latest_version,
    }),
  };
}

/** The documents an approval request covers, or its lead document when it lists none. */
export function approvalDocuments(
  approval: AskApproval | undefined
): readonly AskApprovalDocument[] {
  if (approval === undefined) return [];
  const { documents } = approval;
  if (documents !== null && documents !== undefined && documents.length > 0) return documents;
  return [
    {
      artifact_id: approval.artifact_id,
      name: approval.name,
      requested_version: approval.requested_version,
      version: approval.version,
    },
  ];
}

/** The surface and versions a refusal answers. A kept Retry carries its reader's press across
 *  remounts; a refusal with no captured press grants no focus (`pressOfKeptRetry`). */
export interface FormRefusalPress {
  readonly surface: number;
  readonly at: number;
  readonly handOff?: WritePress;
  /** Whether the press grants the focus, read once: when the press is made (`pressOn`), true, or
   *  when it is read back (`pressOfKeptRetry`), true only while the watch of the reader's captured
   *  Retry has not seen the reader move away, and false with no captured Retry. Whether the focus
   *  is still free when a surface gives it is read apart from this, then (`focusIsFreeFor`). */
  readonly byReader: boolean;
  readonly versions: string | undefined;
}

const refusals = new Map<string, FormRefusal>();
const listeners = keyedListeners();
/** The order of draws and presses: each surface and each press takes the next number. */
let moments = 0;
/** The surfaces that are in the page now. */
const drawn = new Set<number>();

/** The watch of the last press (`pressOn`): the press it watches (`FormRefusalPress.at`), the
 *  nodes of the surface pressed (`inSurface`), whether the reader has moved the focus out of that
 *  surface since the press, and what ends the watch. A kept Retry also names its write and store,
 *  so a surface drawn in place of the pressing one reads the same press, never a new grant. */
interface PressWatch {
  readonly press: FormRefusalPress;
  readonly retryOf?: { readonly queryClient: QueryClient; readonly id: number };
  readonly inSurface: (node: Node) => boolean;
  moved: boolean;
  readonly end: () => void;
}
/** The one press watched: a press ends the watch of the press before it. */
let watched: PressWatch | null = null;

/** Ends the watch of the last press, if one is on. */
function endPressWatch(): void {
  watched?.end();
  watched = null;
}

/** This surface's number, in the order of draws and presses, for as long as it is in the page. */
export function useRefusalSurface(): number {
  const [surface] = useState(() => ++moments);
  useEffect(() => {
    drawn.add(surface);
    return () => {
      drawn.delete(surface);
    };
  }, [surface]);
  return surface;
}

/**
 * A press of Approve on `surface`, for the versions it judges (`requestVersions`). `inSurface`
 * says which nodes are the surface pressed: its own, and any place its own hand-off puts the focus
 * while the press is out. The press also captures the shared held-control hand-off (`pressOfWrite`),
 * whose automatic landing is no move of the reader's. A focus on the body says only that the
 * control holding it went, not who took it, and a removal or a disable that drops it sends no event.
 * So the press watches the reader's focus from here on (`watchFocusLeaving`): a focus that comes
 * to a node outside those places, or a pointer press outside the surface, is the reader moving on,
 * and a focus on the body is then no longer the press's to take (`focusIsFreeFor`). The watch ends
 * when the press's refusal is let go or a surface answers the focus it owes
 * (`takeFormRefusalFocus`), when its write settles with no refusal kept (`settlePress`), or at the
 * next press. A kept Retry passes `retryOf`, so its refusal can read this press after its surface
 * remounts (`pressOfKeptRetry`).
 */
export function pressOn(
  surface: number,
  versions: string | undefined,
  inSurface: (node: Node) => boolean,
  retryOf?: PressWatch["retryOf"]
): FormRefusalPress {
  endPressWatch();
  const press: FormRefusalPress = {
    at: ++moments,
    byReader: true,
    handOff: pressOfWrite(),
    surface,
    versions,
  };
  const watch: PressWatch = {
    press,
    retryOf,
    end: watchFocusLeaving(
      (node, by) =>
        inSurface(node) ||
        (by === "focus" &&
          node instanceof Element &&
          focusOnHeldControlLanding(press.handOff ?? null, node)),
      () => {
        watch.moved = true;
      }
    ),
    inSurface,
    moved: false,
  };
  watched = watch;
  return press;
}

/** The reader's captured Retry of this store's kept write, with the versions the refusal now
 *  judges. It survives a surface remount, and grants the focus (`byReader`) only while its watch
 *  has not seen the reader move away; it never revives a watch another press ended. With no
 *  captured Retry, the refusal still has a surface and versions to show under, but owes no focus
 *  (`byReader` false); reading it starts no watch. */
export function pressOfKeptRetry(
  queryClient: QueryClient,
  id: number,
  surface: number,
  versions: string | undefined
): FormRefusalPress {
  const retry = watched?.retryOf;
  if (retry?.queryClient === queryClient && retry.id === id && watched !== null) {
    const { press } = watched;
    if (surface === press.surface || (!drawn.has(press.surface) && surface > press.at)) {
      return { ...press, byReader: !watched.moved, versions };
    }
  }
  return { at: ++moments, byReader: false, surface, versions };
}

/** Ends the watch of `press` once its write has settled with no refusal kept: only a refusal of
 *  that press reads the watch (`focusIsFreeFor`), so its listeners would otherwise run on until
 *  the next press for nothing. A watch a later press started is that press's, and stays. */
export function settlePress(press: FormRefusalPress | undefined): void {
  if (press !== undefined && watched?.press.at === press.at) endPressWatch();
}

/** Keeps `error` as the refusal of `key` that answers `press`, owing the focus only where the press
 *  grants it (`FormRefusalPress.byReader`), or lets the refusal of `key` go. */
export function setFormRefusal(
  key: string,
  refusal: { readonly error: ApiError; readonly press: FormRefusalPress } | undefined
): void {
  if (refusal === undefined && !refusals.has(key)) return;
  // A refusal let go owes no focus, so the watch of the press it answers has nothing to tell.
  if (refusal === undefined && watched?.press.at === refusals.get(key)?.press.at) endPressWatch();
  if (refusal === undefined) refusals.delete(key);
  else refusals.set(key, { ...refusal, focusOwed: refusal.press.byReader, reasonOwed: true });
  listeners.tell(key);
}

/** The refusal of `key` at `versions`, or undefined. The component re-renders when it changes. */
export function useFormRefusal(key: string, versions: string | undefined): ApiError | undefined {
  const subscribe = useCallback(
    (listener: () => void) => listeners.subscribe(key, listener),
    [key]
  );
  const refusal = useSyncExternalStore(subscribe, () => refusals.get(key));
  return refusal === undefined || refusal.press.versions !== versions ? undefined : refusal.error;
}

/**
 * Whether `surface` gives the focus that the press of `key`'s refusal owes, which one surface
 * answers, once. The original surface claims it. A newly drawn surface can stand in only after
 * the original leaves, while the focus is free for `root` (`focusIsFreeFor`). A replacement answer
 * form can also stand in while the shared hand-off from this press still holds focus in the same
 * region and the reader has not moved away. Another surface that shows the refusal, such as a
 * second ask body of the same request on the page, answers nothing: the focus stays where the
 * person pressed. The original answer form can restore its own disabled control while the press's
 * watch is live. Neither rule takes focus from where the reader moved it, the body a live update
 * left it on included.
 */
export function takeFormRefusalFocus(
  key: string,
  surface: number,
  root: Element | null,
  caller: { kind: "chip" } | { kind: "answerForm"; restoreDisabled: boolean }
): boolean {
  const refusal = refusals.get(key);
  if (refusal === undefined || !refusal.focusOwed) return false;
  const { press } = refusal;
  const free = focusIsFreeFor(root, press);
  const stillByReader = watched?.press.at === press.at && !watched.moved;
  const stillAtHandOff =
    surface !== press.surface &&
    stillByReader &&
    caller.kind === "answerForm" &&
    root !== null &&
    focusOnHeldControlLanding(press.handOff ?? null, root);
  if (surface !== press.surface) {
    if (drawn.has(press.surface) || surface <= press.at || (!free && !stillAtHandOff)) return false;
  }
  refusal.focusOwed = false;
  if (watched?.press.at === press.at) endPressWatch();
  // Restoring a disabled control and reclaiming the shared landing both require the reader's
  // still-live press; neither revives a watch that a move away or another press ended.
  return (
    free ||
    stillAtHandOff ||
    (stillByReader &&
      surface === press.surface &&
      caller.kind === "answerForm" &&
      caller.restoreDisabled)
  );
}

/** Whether the reason of `key`'s refusal is still to go in the request's draft, and takes it once:
 *  the draft belongs to the request, so the first ask body that asks puts the reason there for
 *  each ask body, and an ask body drawn later leaves the text as the person changed it. */
export function takeFormRefusalReason(key: string): boolean {
  const refusal = refusals.get(key);
  if (refusal === undefined || !refusal.reasonOwed) return false;
  refusal.reasonOwed = false;
  return true;
}

/**
 * Whether a surface may give the focus that `press` owes without taking it from where the reader
 * moved it: the focus is on a control inside `root`, or, while the reader has not moved the focus
 * out of the surface pressed since the press (`pressOn`), on no control, on an element that holds
 * `root`, where Safari's pointer press of Approve puts it (`focusIsLoose`), or on a node of that
 * surface, the place its hand-off put the focus included. Once the reader has moved it out, a
 * focus on the body may be there because a live update took away the control they moved to, and
 * it stays there. A press whose watch a later press ended is one the reader moved on from.
 */
function focusIsFreeFor(root: Element | null, press: FormRefusalPress): boolean {
  const active = document.activeElement;
  if (root?.contains(active) === true) return true;
  if (watched?.press.at !== press.at || watched.moved) return false;
  return focusIsLoose(root) || (active !== null && watched.inSurface(active));
}

/** Forgets every refusal and ends the press's watch, for the unit-test preload, since the store
 *  outlives any one render. */
export function resetFormRefusals(): void {
  refusals.clear();
  endPressWatch();
}
