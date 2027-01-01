import { spyOn } from "bun:test";
import type { Comment } from "@legion/contracts";
import { act } from "@testing-library/react";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { KEY } from "../decision-card/decision-fixture";
import type { TreeNode } from "./issue-tree";

export function waitInAct(ms: number, first?: () => void): Promise<void> {
  return act(async () => {
    first?.();
    const waited = Promise.withResolvers<void>();
    setTimeout(waited.resolve, ms);
    await waited.promise;
  });
}

export interface HeldFrames {
  readonly asked: () => number[];
  readonly restore: () => void;
  readonly run: (frames?: readonly number[]) => Promise<void>;
  readonly runNow: (frames?: readonly number[]) => void;
}

export function framesByHand(): HeldFrames {
  const asked = new Map<number, FrameRequestCallback>();
  let last = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    last += 1;
    asked.set(last, callback);
    return last;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((frame) => {
    asked.delete(frame);
  });
  const runNow = (frames: readonly number[] = [...asked.keys()]): void => {
    for (const frame of frames) {
      const callback = asked.get(frame);
      asked.delete(frame);
      callback?.(performance.now());
    }
  };
  return {
    asked: () => [...asked.keys()],
    restore: () => {
      request.mockRestore();
      cancel.mockRestore();
    },
    run: (frames) =>
      act(async () => {
        runNow(frames);
      }),
    runNow,
  };
}

export function readComment(
  id: string,
  at: number,
  reply_to: string | null = null,
  author: Comment["author"] = { id: "alice", kind: "user" }
): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    answers: reply_to,
    ask_id: null,
    author,
    body: `The words of ${id}.`,
    created_at: `2026-11-05T01:${String(at).padStart(2, "0")}:00Z`,
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

export const TWO_THREADS: readonly Comment[] = [
  readComment("head-a", 1),
  readComment("reply-a", 2, "head-a"),
  readComment("head-b", 3),
  readComment("reply-b", 4, "head-b"),
];

export function nodesInOrder(root: TreeNode): TreeNode[] {
  return [root, ...root.children.flatMap(nodesInOrder)];
}
