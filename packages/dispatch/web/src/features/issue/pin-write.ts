import type { QueryClient } from "@tanstack/react-query";
import { api, ApiError, issueStateOf, type WriteBounds } from "../../api/client";
import { holdBackReads, replaceQueryData } from "../../api/query-client";
import type { PinnedItemV2, UserIssueState, UserState } from "../../api/types";
import { type Shape, shape } from "../writes/tab-storage";
import { writesOf } from "../writes/useWrites";
import { defineWriteKind, ofKind } from "../writes/write-kind";
import { isLive } from "../writes/write-rows";
import type { Writes } from "../writes/write-store";
import { isPinned, pinnedItemOf, stateForIssue, withIssueState } from "./pins";

export type PinStateOperation = { readonly id: string; readonly op: "pin" | "unpin" };

interface PinWrite {
  readonly issueKey: string;
  readonly operation: PinStateOperation;
}

const keptPin = shape.record({
  issueKey: shape.string,
  operation: shape.record({ id: shape.string, op: shape.oneOf("pin", "unpin") }),
}) satisfies Shape<PinWrite>;

export function applyPinStateOperation(
  pinnedItems: readonly PinnedItemV2[],
  { id, op }: PinStateOperation
): PinnedItemV2[] {
  if (op === "unpin") return pinnedItems.filter((item) => !isPinned([item], id));
  return isPinned(pinnedItems, id) ? [...pinnedItems] : [...pinnedItems, pinnedItemOf(id)];
}

const authoritative = new Map<string, UserIssueState>();

function staleState(error: unknown): UserIssueState | undefined {
  return error instanceof ApiError &&
    error.code === "PRECONDITION_FAILED" &&
    error.state !== undefined
    ? issueStateOf(error.state)
    : undefined;
}

function pinAttempt({ issueKey, operation }: PinWrite) {
  return async (bounds: WriteBounds): Promise<UserIssueState> => {
    let base = authoritative.get(issueKey) ?? (await api.getIssueState(issueKey));
    for (let stale = 0; ; stale += 1) {
      const pins = {
        pinned_items: applyPinStateOperation(base.pinned_items, operation),
        seq: base.seq + 1,
      };
      try {
        await api.putIssueState(issueKey, pins, { ...bounds, key: `${bounds.key}.${pins.seq}` });
        const next = { ...base, ...pins };
        authoritative.set(issueKey, next);
        return next;
      } catch (error) {
        const current = staleState(error);
        if (current === undefined || stale > 0) throw error;
        authoritative.set(issueKey, current);
        base = current;
      }
    }
  };
}

function pinsOut(writes: Writes, issueKey: string): boolean {
  return writes.rows().some((row) => {
    const pin = ofKind(row, pinWrite);
    return pin?.detail.issueKey === issueKey && isLive(pin);
  });
}

const pinWrite = defineWriteKind<PinWrite>({
  kept: keptPin,
  landed: (client, write, answer) => {
    const { issueKey } = write.detail;
    if (pinsOut(writesOf(client), issueKey)) return;
    authoritative.delete(issueKey);
    if (answer === null) {
      void client.invalidateQueries({ queryKey: ["user-state"] });
      return;
    }
    const { pinned_items, seq } = answer as UserIssueState;
    replaceQueryData<UserState>(client, ["user-state"], (current) =>
      withIssueState(current, issueKey, { pinned_items, seq })
    );
  },
  name: "pin",
  reset: () => authoritative.clear(),
  resume: (detail) => pinAttempt(detail),
  undone: (client, write) => {
    authoritative.delete(write.detail.issueKey);
    void client.invalidateQueries({ queryKey: ["user-state"] });
  },
});

export function writePin(
  client: QueryClient,
  issueKey: string,
  operation: PinStateOperation | ((pinnedItems: readonly PinnedItemV2[]) => PinStateOperation)
): void {
  let applied: PinStateOperation | undefined;
  const release = holdBackReads(client, { keys: [["user-state"]] });
  replaceQueryData<UserState>(client, ["user-state"], (current) => {
    const { pinned_items } = stateForIssue(current, issueKey);
    applied = typeof operation === "function" ? operation(pinned_items) : operation;
    return withIssueState(current, issueKey, {
      pinned_items: applyPinStateOperation(pinned_items, applied),
    });
  });
  if (applied === undefined) {
    release();
    return;
  }
  const detail = { issueKey, operation: applied };
  writesOf(client)
    .run({
      detail,
      kind: pinWrite,
      label: `${applied.op === "pin" ? "Pin" : "Unpin"} on ${issueKey}`,
      presentation: "indicator",
      target: `pin:${issueKey}`,
      method: "PATCH",
      write: pinAttempt(detail),
    })
    .catch(() => {})
    .finally(release);
}

export function resetPinState(): void {
  authoritative.clear();
}
