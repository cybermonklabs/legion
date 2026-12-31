import {
  hashKey,
  notifyManager,
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useLayoutEffect, useSyncExternalStore } from "react";

import { isReviewVersionMoved, writeRequest } from "../../api/client";
import { readState } from "../../api/page-error";
import type { Artifact } from "../../api/types";
import { keyMintedAt } from "../../lib/send-key";
import { SendStoppedError } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import type { KeptWrite } from "../writes/write-storage";
import {
  defineWriteKind,
  ofKind,
  plainWrite,
  useWriteSelection,
  useWrites,
  type Write,
  type WriteKind,
  writesOf,
} from "../writes/write-store";

export const DOCUMENT_UNREADABLE =
  "This document can no longer be read. You can review it once it can be read again.";

export const DOCUMENT_MAY_BE_OLD =
  "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.";

const REVIEW_NOT_LOADED =
  "What this review covers has not loaded here yet. Open the page where you made it, and you can retry once it loads.";

export interface ReviewScope {
  readonly others: readonly QueryKey[];
  readonly read: QueryKey;
  readonly requested: { readonly artifactId: string; readonly version: number } | null;
}

const scopeFields = {
  others: shape.array(shape.array(shape.unknown)),
  read: shape.array(shape.unknown),
  requested: shape.nullable(shape.record({ artifactId: shape.string, version: shape.number })),
};

export const keptScope = shape.record(scopeFields) satisfies Shape<ReviewScope>;

interface ReviewWrite extends ReviewScope {
  readonly reason?: string | undefined;
}

const keptReason = shape.record({ reason: shape.optional(shape.string) });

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

export function reviewRefusal(client: QueryClient, { others, read }: ReviewScope): string | null {
  const kinds = new Set([read, ...others].map((queryKey) => readState(client, queryKey).kind));
  if (kinds.has("refused")) return DOCUMENT_UNREADABLE;
  if (kinds.has("old") || kinds.has("failed")) return DOCUMENT_MAY_BE_OLD;
  return null;
}

function notLoaded(client: QueryClient, { others, read }: ReviewScope, drawn: boolean): boolean {
  return (drawn ? others : [read, ...others]).some(
    (queryKey) => !isCurrentText(queryKey) && readState(client, queryKey).kind === "loading"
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
            (event.action.type === "error" || event.action.type === "success"))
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

const REVIEW_KIND = "review";

const UNVERSIONED_REVIEWS = "/api/v1/artifacts/{id}/reviews";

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

function plainReview(
  { detail, kind, request }: KeptWrite,
  artifactId: string
): Pick<ReviewWrite, "reason"> | undefined {
  if (
    kind !== plainWrite.name ||
    detail !== null ||
    request?.method !== "POST" ||
    request.path !== writeRequest("post", UNVERSIONED_REVIEWS, { id: artifactId }).path ||
    !("body" in request) ||
    !reviewBody(request.body)
  ) {
    return undefined;
  }
  return "reason" in request.body ? { reason: request.body.reason } : {};
}

function adoptReview(kept: KeptWrite): KeptWrite | undefined {
  const { detail, kind, reviewScope, subject } = kept;
  if (!subject?.startsWith(REVIEW_SUBJECT)) return undefined;
  const artifactId = subject.slice(REVIEW_SUBJECT.length);
  const review =
    kind === REVIEW_KIND && keptReason(detail) ? detail : plainReview(kept, artifactId);
  if (review === undefined) return undefined;
  const scope: ReviewScope = keptScope(reviewScope)
    ? reviewScope
    : { others: [], read: ["artifact", artifactId], requested: null };
  return { ...kept, detail: { ...scope, reason: review.reason }, kind: REVIEW_KIND };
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

function firstPressedAt({ key }: Write): number {
  return keyMintedAt(key) ?? 0;
}

function movedReview(row: Write): Write<ReviewWrite> | undefined {
  const review = ofKind(row, reviewWrite);
  return review?.status === "refused" && isReviewVersionMoved(review.refusal) ? review : undefined;
}

function movedReviews(client: QueryClient, { subject }: Write): readonly Write<ReviewWrite>[] {
  if (subject === undefined) return [];
  return writesOf(client)
    .picked({ subject })
    .flatMap((row) => movedReview(row) ?? []);
}

export function refusedReviews(
  rows: readonly Write[]
): readonly [answered: Error | undefined, reason: string | undefined] {
  let answered: Error | undefined;
  let reason: string | undefined;
  for (const row of [...rows].sort((a, b) => firstPressedAt(a) - firstPressedAt(b))) {
    if (row.status !== "refused") continue;
    answered = row.refusal instanceof SendStoppedError ? undefined : row.refusal;
    reason = movedReview(row)?.detail.reason ?? reason;
  }
  return [answered, reason];
}

export const reviewWrite = defineWriteKind<ReviewWrite>({
  adopts: adoptReview,
  draft: (write) => write.detail.reason,
  kept: shape.record({ ...scopeFields, reason: shape.optional(shape.string) }),
  landed: (client, write, answer, awaited) => {
    for (const moved of movedReviews(client, write)) {
      if (firstPressedAt(moved) < firstPressedAt(write)) writesOf(client).supersede(moved.id);
    }
    if (!awaited || answer === null) void client.invalidateQueries();
  },
  name: REVIEW_KIND,
  refused: (client, write) => {
    if (movedReview(write) === undefined) return;
    for (const { detail, id } of movedReviews(client, write)) {
      if (id === write.id) continue;
      if (detail.reason === undefined || detail.reason === write.detail.reason) {
        writesOf(client).supersede(id);
      }
    }
    void client.invalidateQueries();
  },
  retryRefusal: (client, { detail, status, subject }) => {
    const drawn = scopeDrawn(client, subject);
    const others = detail.others.filter((queryKey) => !drawn || !isCurrentText(queryKey));
    const refusal = reviewRefusal(client, withOpenTexts(client, subject, { ...detail, others }));
    if (refusal !== null || status !== "refused") return refusal;
    return notLoaded(client, detail, drawn) ? REVIEW_NOT_LOADED : null;
  },
  storedAs: ({ detail, ...kept }) => {
    const { reason, ...reviewScope } = detail as ReviewWrite;
    return { ...kept, detail: { reason }, reviewScope };
  },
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
    ...kept,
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
