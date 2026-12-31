import type { QueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useState, useSyncExternalStore } from "react";

import { type ApiError, isSpecFormRefusal } from "../../api/client";
import type { Artifact, ArtifactApproval, AskApproval, AskApprovalDocument } from "../../api/types";
import {
  focusOnHeldControlLanding,
  pressOfWrite,
  type WritePress,
} from "../../components/focus-place";
import { keyedListeners } from "../../lib/keyed-listeners";
import { focusIsLoose, watchFocusLeaving } from "../shell/roving";
import type { KeptSurfaceWrite } from "../writes/useKeyedWrite";
import { useWriteSelection, writesOf } from "../writes/write-store";

interface FormRefusal {
  readonly error: ApiError;
  readonly press: FormRefusalPress;
  readonly row?: number;
  readonly sent?: unknown;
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

export function approvalRefusalRead(artifact: Pick<Artifact, "approval" | "id">): {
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
const ofOlderVersions = new WeakSet<Error>();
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
  refusal: Pick<FormRefusal, "error" | "press" | "row" | "sent"> | undefined
): void {
  const before = refusals.get(key);
  if (refusal === undefined) {
    if (before === undefined) return;
    if (watched?.press.at === before.press.at) endPressWatch();
    refusals.delete(key);
  } else {
    const again = before?.error === refusal.error;
    const { byReader } = refusal.press;
    if (again && !byReader) return;
    const reasonOwed = again ? before.reasonOwed : true;
    refusals.set(key, { ...refusal, focusOwed: byReader, reasonOwed });
  }
  listeners.tell(key);
}

export function showFormRefusal(
  client: QueryClient,
  key: string,
  error: Error,
  press: FormRefusalPress,
  shown: ReturnType<typeof approvalRefusalRead>,
  body?: unknown
): boolean {
  if (!isSpecFormRefusal(error)) return false;
  if (key === shown.key && press.versions !== shown.versions) {
    if (press.byReader) ofOlderVersions.add(error);
    return false;
  }
  const writes = writesOf(client);
  const row = writes.refusedWith(error)?.id;
  const sent = row === undefined ? body : writes.requestOf(row)?.body;
  setFormRefusal(key, { error, press, row, sent });
  return true;
}

export function refusedForOlderVersion(error: Error | null): boolean {
  return error !== null && ofOlderVersions.has(error);
}

export function showKeptRefusal({
  client,
  error,
  key,
  row,
  surface,
  versions,
}: {
  readonly client: QueryClient;
  readonly error: Error;
  readonly key: string;
  readonly row: number;
  readonly surface: number;
  readonly versions: string | undefined;
}): void {
  const about = writesOf(client).picked({ id: row })[0]?.about;
  const press = pressOfKeptRetry(client, row, surface, about);
  if (!showFormRefusal(client, key, error, press, { key, versions })) settlePress(press);
}

export function useFormRefusal(key: string, versions: string | undefined): ApiError | undefined {
  const subscribe = useCallback(
    (listener: () => void) => listeners.subscribe(key, listener),
    [key]
  );
  const refusal = useSyncExternalStore(subscribe, () => refusals.get(key));
  const row = refusal?.row;
  const saidByRow = useWriteSelection(
    `form-refusal:${row ?? ""}`,
    row === undefined ? [] : [{ id: row }],
    ([each]) => (each?.status === "refused" ? each.refusal : undefined)
  );
  if (refusal === undefined || refusal.press.versions !== versions) return undefined;
  return row === undefined || saidByRow === refusal.error ? refusal.error : undefined;
}

export function useFormRefusalFocusOwed(key: string): boolean {
  const subscribe = useCallback(
    (listener: () => void) => listeners.subscribe(key, listener),
    [key]
  );
  return useSyncExternalStore(subscribe, () => refusals.get(key)?.focusOwed === true);
}

export function keptOfVersions<K extends Pick<KeptSurfaceWrite, "about" | "alert" | "refusal">>(
  kept: K | undefined,
  versions: string | undefined
): K | undefined {
  if (kept === undefined || kept.alert || !isSpecFormRefusal(kept.refusal)) return kept;
  return kept.about === undefined || kept.about === versions ? kept : undefined;
}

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
  return (
    free ||
    stillAtHandOff ||
    (stillByReader &&
      surface === press.surface &&
      caller.kind === "answerForm" &&
      caller.restoreDisabled)
  );
}

export function takeFormFindings(
  client: QueryClient,
  key: string
): { readonly sent: unknown } | undefined {
  const refusal = refusals.get(key);
  if (refusal === undefined) return undefined;
  const { reasonOwed, row, sent } = refusal;
  refusal.reasonOwed = false;
  const owed = row === undefined ? reasonOwed : writesOf(client).once(row, "for its refusal");
  return owed ? { sent } : undefined;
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
