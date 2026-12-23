import type { AgentStreamMessage } from "@legion/contracts";

import {
  type AgentConversation,
  compareMessages,
  messageRecordKey,
  readTranscriptKey,
  withoutTurns,
} from "./conversation";
import { readRenderableFrame } from "./renderable-frame";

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
  readonly from: number;
  readonly ids: ReadonlySet<string>;
}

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

interface HeldLines {
  readonly gaps: readonly {
    readonly older: AgentStreamMessage;
    readonly newer: AgentStreamMessage;
  }[];
  readonly pendingGap: { readonly older: AgentStreamMessage } | undefined;
}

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
