import type { AgentStreamMessage } from "@legion/contracts";

import {
  type AgentConversation,
  compareMessages,
  messageRecordKey,
  readTranscriptKey,
  withoutTurns,
} from "./conversation";
import { readRenderableFrame } from "./renderable-frame";

/** The turns a replay or a page carries: their ids, the times of the first and of the last, and the
 *  lowest sequence among its records. */
export interface CarriedTurns {
  readonly ids: ReadonlySet<string>;
  readonly from: number;
  readonly to: number;
  readonly lowest: number;
}

export function carriedTurns(frames: readonly unknown[]): CarriedTurns | undefined {
  let from = Number.POSITIVE_INFINITY;
  let to = Number.NEGATIVE_INFINITY;
  let lowest = Number.POSITIVE_INFINITY;
  const ids = new Set<string>();
  for (const value of frames) {
    const frame = readRenderableFrame(value);
    if (frame?.kind !== "message" && frame?.kind !== "tool-result") continue;
    lowest = Math.min(lowest, frame.seq);
    if (frame.kind !== "message") continue;
    ids.add(frame.message.id);
    from = Math.min(from, frame.message.at);
    to = Math.max(to, frame.message.at);
  }
  return ids.size === 0 ? undefined : { from, ids, lowest, to };
}

/** Whether the view applied records and numbered every one below `lowest`, as a later process of
 *  the session numbers each record it sends. */
export function appliedBelow(conversation: AgentConversation, lowest: number): boolean {
  let applied = false;
  for (const [key, seq] of Object.entries(conversation.applied)) {
    if (readTranscriptKey(key) === undefined) continue;
    if (seq >= lowest) return false;
    applied = true;
  }
  return applied;
}

export interface ReplacedTurns {
  /** The time of the reply's first turn, where the stretch it speaks for starts. */
  readonly from: number;
  readonly ids: ReadonlySet<string>;
}

/**
 * The held turns a replay or a page takes the place of: each from its first turn's time to `to` that
 * it does not carry and that was applied below `below`, as a turn a page brought counts. A replay
 * carries every turn its publisher holds from its first turn on, and a page every turn of its
 * stretch, so such a turn is a copy an earlier process of the session sent: a new process numbers
 * its frames above the last one's, and one whose plugin changed sends the same lines under ids of
 * its own. Time bounds the stretch, not place, since two copies of one line can share their time
 * and differ in their tie.
 */
export function replacedTurns(
  conversation: AgentConversation,
  carried: CarriedTurns,
  below: number,
  to = Number.POSITIVE_INFINITY
): ReplacedTurns | undefined {
  const ids = new Set<string>();
  for (const { at, id } of conversation.messages) {
    if (
      at >= carried.from &&
      at <= to &&
      !carried.ids.has(id) &&
      (conversation.applied[messageRecordKey(id)] ?? 0) < below
    ) {
      ids.add(id);
    }
  }
  return ids.size === 0 ? undefined : { from: carried.from, ids };
}

/** The lines a history holds between its turns, and the pending line after its last. */
interface HeldLines {
  readonly gaps: readonly {
    readonly older: AgentStreamMessage;
    readonly newer: AgentStreamMessage;
  }[];
  readonly pendingGap: { readonly older: AgentStreamMessage } | undefined;
}

/**
 * The transcript without the turns a replay or a page took the place of (`replacedTurns`), which go
 * only once the reply is accepted: where they stood shows where the held turns met it. A line or the
 * pending line after one of them lies in the stretch the reply speaks for, and goes, as does a line
 * inside that stretch; a line from before the stretch to one of them ends at the turn now held next.
 */
export function withoutReplaced<History extends HeldLines>(
  transcript: { readonly conversation: AgentConversation; readonly history: History },
  replaced: ReplacedTurns | undefined
): { readonly conversation: AgentConversation; readonly history: History } {
  if (replaced === undefined) return transcript;
  const { from, ids } = replaced;
  const conversation = withoutTurns(transcript.conversation, ids);
  const { history } = transcript;
  const gaps = history.gaps.flatMap((gap): History["gaps"][number][] => {
    if (ids.has(gap.older.id)) return [];
    if (!ids.has(gap.newer.id)) return [gap];
    const newer =
      gap.older.at < from
        ? conversation.messages.find((message) => compareMessages(message, gap.older) > 0)
        : undefined;
    return newer === undefined ? [] : [{ ...gap, newer }];
  });
  const { pendingGap } = history;
  return {
    conversation,
    history: {
      ...history,
      gaps,
      pendingGap: pendingGap !== undefined && ids.has(pendingGap.older.id) ? undefined : pendingGap,
    },
  };
}
