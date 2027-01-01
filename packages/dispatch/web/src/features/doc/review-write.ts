import type { QueryClient } from "@tanstack/react-query";

import { isReviewVersionMoved } from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import { shape } from "../writes/tab-storage";
import { writesOf } from "../writes/useWrites";
import { byFirstPress, type Write } from "../writes/write-rows";
import { defineWriteKind, ofKind } from "../writes/write-store";

interface ReviewWrite {
  readonly reason?: string;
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

export const reviewWrite = defineWriteKind<ReviewWrite>({
  draft: (write) => write.detail.reason,
  kept: shape.record({ reason: shape.optional(shape.string) }),
  landed: (client, write, answer, awaited) => {
    for (const moved of movedReviews(client, write)) {
      if (byFirstPress(moved, write) < 0) writesOf(client).supersede(moved.id);
    }
    if (!awaited || answer === null) void client.invalidateQueries();
  },
  name: "review",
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
});

export function refusedReviews(
  rows: readonly Write[]
): readonly [answered: Error | undefined, reason: string | undefined] {
  let answered: Error | undefined;
  let reason: string | undefined;
  for (const row of [...rows].sort(byFirstPress)) {
    if (row.status !== "refused") continue;
    answered = row.refusal instanceof SendStoppedError ? undefined : row.refusal;
    reason = movedReview(row)?.detail.reason ?? reason;
  }
  return [answered, reason];
}
