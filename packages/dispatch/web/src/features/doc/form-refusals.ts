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

interface FormRefusal {
  readonly error: ApiError;
  readonly press: FormRefusalPress;
  focusOwed: boolean;
  reasonOwed: boolean;
}

export function requestRefusalKey(askId: string): string {
  return `ask:${askId}`;
}

function approvalRefusalKey(
  approval: Pick<ArtifactApproval, "ask_id" | "state"> | undefined,
  artifactId: string
): string {
  return approval?.state === "awaiting" && approval.ask_id !== undefined
    ? requestRefusalKey(approval.ask_id)
    : `artifact:${artifactId}`;
}

interface RequestDocument {
  readonly artifact_id: string;
  readonly version: number;
}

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

export interface FormRefusalPress {
  readonly surface: number;
  readonly at: number;
  readonly handOff?: WritePress;
  readonly byReader: boolean;
  readonly versions: string | undefined;
}

const refusals = new Map<string, FormRefusal>();
const listeners = keyedListeners();
let moments = 0;
const drawn = new Set<number>();

interface PressWatch {
  readonly press: FormRefusalPress;
  readonly retryOf?: { readonly queryClient: QueryClient; readonly id: number };
  readonly inSurface: (node: Node) => boolean;
  moved: boolean;
  readonly end: () => void;
}
let watched: PressWatch | null = null;

function endPressWatch(): void {
  watched?.end();
  watched = null;
}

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

export function settlePress(press: FormRefusalPress | undefined): void {
  if (press !== undefined && watched?.press.at === press.at) endPressWatch();
}

export function setFormRefusal(
  key: string,
  refusal: { readonly error: ApiError; readonly press: FormRefusalPress } | undefined
): void {
  if (refusal === undefined && !refusals.has(key)) return;
  if (refusal === undefined && watched?.press.at === refusals.get(key)?.press.at) endPressWatch();
  if (refusal === undefined) refusals.delete(key);
  else refusals.set(key, { ...refusal, focusOwed: refusal.press.byReader, reasonOwed: true });
  listeners.tell(key);
}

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

export function takeFormRefusalReason(key: string): boolean {
  const refusal = refusals.get(key);
  if (refusal === undefined || !refusal.reasonOwed) return false;
  refusal.reasonOwed = false;
  return true;
}

function focusIsFreeFor(root: Element | null, press: FormRefusalPress): boolean {
  const active = document.activeElement;
  if (root?.contains(active) === true) return true;
  if (watched?.press.at !== press.at || watched.moved) return false;
  return focusIsLoose(root) || (active !== null && watched.inSurface(active));
}

export function resetFormRefusals(): void {
  refusals.clear();
  endPressWatch();
}
