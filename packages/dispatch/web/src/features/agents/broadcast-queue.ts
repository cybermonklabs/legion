import { DELIVERY_CAPABILITIES } from "@legion/contracts/dispatch-api-constants";
import type { BroadcastCreated } from "@legion/contracts/dispatch-api-v2";
import type { QueryClient } from "@tanstack/react-query";
import { api, type WriteBounds } from "../../api/client";
import { agentMessagesQuery } from "../../api/queries";
import { movedToV2 } from "../writes/earlier-conversation-write";
import type { Unseen } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import { defineWriteKind, ofKind, type WriteKind } from "../writes/write-kind";
import type { Write } from "../writes/write-rows";
import type { Writes } from "../writes/write-store";
import { STOPPED_SEND_WORDS } from "../writes/write-words";
import type { BroadcastRequest, RestoredBroadcast } from "./broadcast-plan";

export interface BroadcastSend extends RestoredBroadcast {
  readonly selected: readonly string[];
  readonly picked: boolean;
}

interface Broadcast {
  readonly input: BroadcastRequest;
  readonly selected: readonly string[];
  readonly picked: boolean;
  readonly pressed: number;
}

export interface QueuedSend extends BroadcastSend {
  readonly pressed: number;
}

export type BroadcastSendRow = {
  readonly id: number;
  readonly send: QueuedSend;
  readonly submittedAt: number;
  readonly signingOutElsewhere: boolean;
} & (
  | { readonly status: "queued" }
  | { readonly status: "sending" }
  | {
      readonly status: "late";
      readonly stopping: boolean;
      readonly unseen: Unseen | undefined;
    }
  | { readonly created: BroadcastCreated; readonly status: "sent" }
  | { readonly error: Error; readonly status: "failed" }
);

export const keptBroadcastInput = shape.record({
  body: shape.string,
  delivery: shape.oneOf(...DELIVERY_CAPABILITIES),
  session_ids: shape.array(shape.string),
}) satisfies Shape<BroadcastRequest>;

const keptBroadcast = shape.record({
  input: keptBroadcastInput,
  picked: shape.boolean,
  pressed: shape.number,
  selected: shape.array(shape.string),
}) satisfies Shape<Broadcast>;

function refreshRecipients(client: QueryClient, sessions: readonly string[]): void {
  for (const session of sessions) {
    void client.invalidateQueries({ queryKey: agentMessagesQuery(session).queryKey });
  }
  void client.invalidateQueries({ queryKey: ["broadcast"] });
}

export function defineBroadcastKind<D extends { readonly input: BroadcastRequest }>({
  keepsMade,
  kept,
  name,
  recoverInIndicator,
}: Pick<WriteKind<D>, "keepsMade" | "kept" | "name" | "recoverInIndicator">): WriteKind<D> {
  return defineWriteKind<D>({
    adopts: movedToV2("POST", /^\/api\/v1\/broadcasts$/u),
    draft: (write) => write.detail.input.body,
    keepsMade,
    kept,
    landed: (client, write, answer) =>
      refreshRecipients(
        client,
        answer === null
          ? write.detail.input.session_ids
          : ((answer as BroadcastCreated).recipients ?? []).map((recipient) => recipient.session_id)
      ),
    name,
    recoverInIndicator,
    resume:
      ({ input }, wire) =>
      (bounds) =>
        wire === null ? api.createBroadcast(input, bounds) : api.send(wire, bounds),
  });
}

const broadcastSend = defineBroadcastKind<Broadcast>({
  keepsMade: true,
  kept: keptBroadcast,
  name: "broadcast",
});

export function broadcastWrite(send: RestoredBroadcast) {
  return {
    key: send.key,
    label: `Broadcast to ${send.input.session_ids.length}`,
    made: STOPPED_SEND_WORDS.made,
    method: "POST",
    presentation: "composer",
    target: "broadcast",
    unseen: send.unseen,
    write: (bounds: WriteBounds) => api.createBroadcast(send.input, bounds),
  } as const;
}

export function broadcastRows(rows: readonly Write[]): BroadcastSendRow[] {
  const shown: BroadcastSendRow[] = [];
  for (const row of rows) {
    const write = ofKind(row, broadcastSend);
    if (write === undefined) continue;
    const { input, picked, pressed, selected } = write.detail;
    const base = {
      id: write.id,
      send: { input, key: write.key, picked, pressed, selected },
      signingOutElsewhere: write.signingOutElsewhere,
      submittedAt: write.pressedAt,
    };
    switch (write.status) {
      case "queued":
        shown.push({ ...base, status: write.sent ? "sending" : "queued" });
        break;
      case "sending":
        shown.push({ ...base, status: "sending" });
        break;
      case "late":
        shown.push({
          ...base,
          status: "late",
          stopping: write.stopping,
          unseen: write.unseen,
        });
        break;
      case "made":
        shown.push({ ...base, created: write.answer as BroadcastCreated, status: "sent" });
        break;
      case "refused":
        shown.push({ ...base, error: write.refusal, status: "failed" });
        break;
    }
  }
  return shown.sort((a, b) => b.send.pressed - a.send.pressed);
}

export function enqueueBroadcast(writes: Writes, send: BroadcastSend): void {
  const pressed = Math.max(0, ...broadcastRows(writes.rows()).map((row) => row.send.pressed)) + 1;
  writes
    .run({
      ...broadcastWrite(send),
      detail: { input: send.input, picked: send.picked, pressed, selected: send.selected },
      kind: broadcastSend,
    })
    .catch(() => {});
}
