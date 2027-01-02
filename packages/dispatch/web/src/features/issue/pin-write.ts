import type { UserIssueState, UserState } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { ApiError, api, type WriteBounds } from "../../api/client";
import { holdBackReads, replaceQueryData } from "../../api/query-client";
import { type Shape, shape } from "../writes/tab-storage";
import { writesOf } from "../writes/useWrites";
import { defineWriteKind, ofKind } from "../writes/write-kind";
import { isLive } from "../writes/write-rows";
import type { Writes } from "../writes/write-store";
import { pinnedItemId, pinnedItemMarker, stateForIssue } from "./pins";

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
  dismissed: readonly string[],
  operation: PinStateOperation
): string[] {
  const marker = pinnedItemMarker(operation.id);
  const pinsIt = (item: string) => pinnedItemId(item) === pinnedItemId(marker);
  if (operation.op === "unpin") return dismissed.filter((item) => !pinsIt(item));
  return dismissed.some(pinsIt) ? [...dismissed] : [...dismissed, marker];
}

const authoritative = new Map<string, UserIssueState>();

function staleState(error: unknown): UserIssueState | undefined {
  return error instanceof ApiError && error.code === "STATE_STALE" ? error.state : undefined;
}

function pinAttempt({ issueKey, operation }: PinWrite) {
  return async (bounds: WriteBounds): Promise<UserIssueState> => {
    let base = authoritative.get(issueKey) ?? stateForIssue(await api.getMyState(), issueKey);
    for (let stale = 0; ; stale += 1) {
      try {
        const next = await api.putIssueState(
          issueKey,
          { dismissed: applyPinStateOperation(base.dismissed ?? [], operation), seq: base.seq + 1 },
          bounds
        );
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
    replaceQueryData<UserState>(client, ["user-state"], (current) => ({
      ...current,
      [issueKey]: answer as UserIssueState,
    }));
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
  operation: PinStateOperation | ((dismissed: string[]) => PinStateOperation)
): void {
  let applied: PinStateOperation | undefined;
  const release = holdBackReads(client, { keys: [["user-state"]] });
  replaceQueryData<UserState>(client, ["user-state"], (current) => {
    const state = stateForIssue(current, issueKey);
    applied = typeof operation === "function" ? operation(state.dismissed ?? []) : operation;
    return {
      ...current,
      [issueKey]: {
        ...state,
        dismissed: applyPinStateOperation(state.dismissed ?? [], applied),
      },
    };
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
      method: "PUT",
      write: pinAttempt(detail),
    })
    .catch(() => {})
    .finally(release);
}

export function togglePinnedItem(client: QueryClient, issueKey: string, id: string): void {
  writePin(client, issueKey, (dismissed) => ({
    id,
    op: dismissed.includes(pinnedItemMarker(id)) ? "unpin" : "pin",
  }));
}

export function resetPinState(): void {
  authoritative.clear();
}
