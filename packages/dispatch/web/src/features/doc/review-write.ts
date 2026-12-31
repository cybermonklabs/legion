import {
  hashKey,
  notifyManager,
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useLayoutEffect, useSyncExternalStore } from "react";

import { createArtifactReviewRequest, isReadRefusal } from "../../api/client";
import { readState } from "../../api/page-error";
import type { Artifact } from "../../api/types";
import { type Shape, shape } from "../writes/tab-storage";
import type { KeptWrite } from "../writes/write-storage";
import {
  defineWriteKind,
  plainWrite,
  useWriteSelection,
  useWrites,
  type WriteKind,
} from "../writes/write-store";

export const DOCUMENT_UNREADABLE =
  "This document can no longer be read. You can review it once it can be read again.";

const DOCUMENT_MAY_BE_OLD =
  "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.";

export const REQUEST_IS_NEWER =
  "This request is for a newer version than the text shown here. That version is loading now, and you can review it once it is shown here.";

export const REVIEW_TEXT_HELD = Object.freeze({
  failed:
    "You can request changes once the text of this request is shown here. It could not be loaded.",
  loading:
    "You can request changes once the text of this request is shown here. It is still loading.",
});

const REVIEW_NOT_LOADED =
  "What this review covers has not loaded here yet. Open the page where you made it, and you can retry once it loads.";

export interface ReviewScope {
  readonly others: readonly QueryKey[];
  readonly read: QueryKey;
  readonly requested: { readonly artifactId: string; readonly version: number } | null;
}

export const keptScope = shape.record({
  others: shape.array(shape.array(shape.unknown)),
  read: shape.array(shape.unknown),
  requested: shape.nullable(shape.record({ artifactId: shape.string, version: shape.number })),
}) satisfies Shape<ReviewScope>;

function versionsOf(client: QueryClient, artifactId: string): NonNullable<Artifact["versions"]> {
  return client.getQueryData<Artifact>(["artifact", artifactId])?.versions ?? [];
}

export function newestTextRefused(client: QueryClient, artifactId: string): boolean {
  const newest = Math.max(...versionsOf(client, artifactId).map(({ number }) => number));
  return readState(client, ["artifact", artifactId, "version", newest]).kind === "refused";
}

export function namesNewer(
  client: QueryClient,
  { artifactId, version }: NonNullable<ReviewScope["requested"]>
): boolean {
  const versions = versionsOf(client, artifactId);
  return versions.length > 0 && versions.every(({ number }) => number < version);
}

export function reviewRefusal(
  client: QueryClient,
  { others, read, requested }: ReviewScope
): string | null {
  const kinds = new Set([read, ...others].map((queryKey) => readState(client, queryKey).kind));
  if (kinds.has("refused")) return DOCUMENT_UNREADABLE;
  if (kinds.has("old") || kinds.has("failed")) return DOCUMENT_MAY_BE_OLD;
  return requested !== null && namesNewer(client, requested) ? REQUEST_IS_NEWER : null;
}

function notLoaded(client: QueryClient, scope: ReviewScope, drawn: boolean): boolean {
  const { others, read, requested } = scope;
  return (
    (drawn ? others : [read, ...others]).some(
      (queryKey) => !isCurrentText(queryKey) && readState(client, queryKey).kind === "loading"
    ) ||
    (requested !== null && versionsOf(client, requested.artifactId).length === 0)
  );
}

const refusalListeners = new WeakMap<QueryClient, Set<() => void>>();

export function useReadsRefusal(refusalNow: () => string | null): string | null {
  const client = useQueryClient();
  const subscribe = useCallback(
    (changed: () => void) => {
      const redraw = notifyManager.batchCalls(changed);
      const listeners = refusalListeners.get(client) ?? new Set<() => void>();
      refusalListeners.set(client, listeners);
      listeners.add(redraw);
      const unsubscribe = client.getQueryCache().subscribe((event) => {
        if (
          event.type === "removed" ||
          (event.type === "updated" &&
            (event.action.type === "error" ||
              event.action.type === "success" ||
              (event.action.type === "failed" && isReadRefusal(event.action.error))))
        ) {
          redraw();
        }
      });
      return () => {
        unsubscribe();
        listeners.delete(redraw);
      };
    },
    [client]
  );
  return useSyncExternalStore(subscribe, refusalNow);
}

export function useRetryRefusal(id: number | undefined): string | null {
  const writes = useWrites();
  return useReadsRefusal(() => (id === undefined ? null : writes.retryRefusal(id)));
}

const REVIEW_SUBJECT = "review:";

export function reviewSubject(artifactId: string): string {
  return `${REVIEW_SUBJECT}${artifactId}`;
}

const reviewBody = shape.either(
  shape.record({ state: shape.oneOf("approved") }),
  shape.record({ reason: shape.string, state: shape.oneOf("changes_requested") })
);

export function storedAsPlain(kept: KeptWrite): KeptWrite {
  return { ...kept, detail: null, kind: plainWrite.name, reviewScope: kept.detail };
}

function adoptPlainReview(kept: KeptWrite): KeptWrite | undefined {
  const { detail, kind, request, reviewScope, subject } = kept;
  if (kind !== plainWrite.name || detail !== null || !subject?.startsWith(REVIEW_SUBJECT)) {
    return undefined;
  }
  const artifactId = subject.slice(REVIEW_SUBJECT.length);
  if (
    request?.method !== "POST" ||
    request.path !== createArtifactReviewRequest(artifactId, { state: "approved" }).path ||
    !("body" in request) ||
    !reviewBody(request.body)
  ) {
    return undefined;
  }
  const scope: ReviewScope = keptScope(reviewScope)
    ? reviewScope
    : { others: [], read: ["artifact", artifactId], requested: null };
  return { ...kept, detail: scope, kind: "review" };
}

const drawnReviews = new WeakMap<QueryClient, Map<string, readonly ReviewScope[]>>();

function drawnScopes(client: QueryClient, subject: string | undefined): readonly ReviewScope[] {
  return (subject === undefined ? undefined : drawnReviews.get(client)?.get(subject)) ?? [];
}

function drawScope(client: QueryClient, subject: string, scope: ReviewScope): () => void {
  const change = (scopes: readonly ReviewScope[]) => {
    const drawn = drawnReviews.get(client) ?? new Map<string, readonly ReviewScope[]>();
    drawnReviews.set(client, drawn.set(subject, scopes));
    for (const changed of refusalListeners.get(client) ?? []) changed();
  };
  change([...drawnScopes(client, subject), scope]);
  return () => change(drawnScopes(client, subject).filter((each) => each !== scope));
}

export function scopeDrawn(client: QueryClient, subject: string | undefined): boolean {
  return drawnScopes(client, subject).length > 0;
}

export function withOpenTexts(
  client: QueryClient,
  subject: string | undefined,
  scope: ReviewScope
): ReviewScope {
  const open = drawnScopes(client, subject).flatMap(({ others }) => others.filter(isCurrentText));
  return { ...scope, others: [...scope.others, ...open] };
}

export const reviewWrite = defineWriteKind<ReviewScope>({
  adopts: adoptPlainReview,
  kept: keptScope,
  labelSource: (detail) => ({ fallback: "Review", reads: [detail.read, ...detail.others] }),
  name: "review",
  retryRefusal: (client, { detail, status, subject }) => {
    const drawn = scopeDrawn(client, subject);
    const others = detail.others.filter((queryKey) => !drawn || !isCurrentText(queryKey));
    const refusal = reviewRefusal(client, withOpenTexts(client, subject, { ...detail, others }));
    if (refusal !== null || status !== "refused") return refusal;
    return notLoaded(client, detail, drawn) ? REVIEW_NOT_LOADED : null;
  },
  storedAs: storedAsPlain,
});

export function isVersionText(queryKey: QueryKey): boolean {
  return queryKey[0] === "artifact" && queryKey[2] === "version";
}

function isCurrentText(queryKey: QueryKey): boolean {
  return queryKey[0] === "artifact" && queryKey[2] === "text";
}

function textOf(queryKey: QueryKey): unknown {
  return isVersionText(queryKey) ? queryKey[1] : undefined;
}

function drawnScope(kept: ReviewScope, drawn: ReviewScope): ReviewScope {
  const texts = new Set(drawn.others.map(textOf));
  const others = new Map(
    [
      ...kept.others.filter((queryKey) => {
        if (isCurrentText(queryKey)) return false;
        const text = textOf(queryKey);
        return text === undefined || !texts.has(text);
      }),
      ...drawn.others,
    ].map((queryKey) => [hashKey(queryKey), queryKey])
  );
  return {
    others: [...others.values()],
    read: drawn.read,
    requested: drawn.requested ?? kept.requested,
  };
}

export function useDrawnReview(
  subject: string | undefined,
  scope: ReviewScope,
  kind: WriteKind<ReviewScope> = reviewWrite
): void {
  const client = useQueryClient();
  const writes = useWrites();
  const stopped = useWriteSelection(
    `stopped-reviews:${subject ?? ""}`,
    subject === undefined ? [] : [{ subject }],
    (rows) => rows.filter(({ status }) => status === "refused").map(({ id }) => id)
  );
  const hash = hashKey([scope]);
  useLayoutEffect(() => {
    if (subject === undefined) return undefined;
    const [drawn] = JSON.parse(hash) as [ReviewScope];
    return drawScope(client, subject, drawn);
  }, [client, hash, subject]);
  useLayoutEffect(() => {
    const [drawn] = JSON.parse(hash) as [ReviewScope];
    for (const id of stopped) {
      writes.amend(id, kind, (kept) => {
        const keptRead = hashKey(kept.read);
        const readDrawn = drawnScopes(client, subject).some(
          ({ read }) => hashKey(read) === keptRead
        );
        return drawnScope(kept, readDrawn ? { ...drawn, read: kept.read } : drawn);
      });
    }
  }, [client, hash, kind, stopped, subject, writes]);
}
