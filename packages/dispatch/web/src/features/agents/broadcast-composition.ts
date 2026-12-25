import { type RefObject, useRef, useState } from "react";

import type { MessageDeliveryMode } from "../../api/types";
import { newSendKey } from "../../lib/send-key";
import type { MentionFieldHandle } from "../conversation/MentionField";
import { commandedBody, deliveryPlan } from "../conversation/send-request";
import { resetTextareaHistory } from "../conversation/textarea-history";
import { retriesUnderItsKey } from "../writes/keyed-write";
import type { RestoredBroadcast } from "./broadcast-plan";
import type { BroadcastSend } from "./broadcast-queue";

export interface BroadcastComposition {
  readonly draft: string;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly restored: RestoredBroadcast | null;
  readonly selected: ReadonlySet<string>;
  readonly sendKey: string;
  readonly setDraft: (draft: string) => void;
  readonly setSelected: (update: (current: ReadonlySet<string>) => ReadonlySet<string>) => void;
  readonly restore: (send: BroadcastSend, refusal: Error) => void;
  readonly sent: () => void;
  readonly pressed: () => void;
}

type CompositionState = Omit<
  BroadcastComposition,
  "field" | "pressed" | "restore" | "sent" | "setDraft" | "setSelected"
>;

export function compositionPlan(composition: BroadcastComposition): {
  readonly body: string;
  readonly delivery: MessageDeliveryMode;
} {
  if (composition.restored !== null) return composition.restored.input;
  const plan = deliveryPlan(composition.draft, "steer");
  return { body: plan.body, delivery: plan.delivery ?? "steer" };
}

export function useBroadcastComposition(): BroadcastComposition {
  const [state, setState] = useState<CompositionState>(() => ({
    draft: "",
    restored: null,
    selected: new Set(),
    sendKey: newSendKey(),
  }));
  const field = useRef<MentionFieldHandle | null>(null);
  return {
    ...state,
    field,
    pressed: () => setState((current) => ({ ...current, sendKey: newSendKey() })),
    restore: (send, refusal) => {
      const draft = commandedBody(send.input.body, send.input.delivery);
      resetTextareaHistory(field.current?.textarea() ?? null, draft);
      setState((current) => ({
        ...current,
        draft,
        restored: {
          input: send.input,
          key: retriesUnderItsKey(refusal) ? send.key : newSendKey(),
        },
        selected: new Set(send.selected),
      }));
    },
    sent: () =>
      setState((current) => ({
        ...current,
        draft: "",
        restored: null,
        selected: new Set(),
        sendKey: newSendKey(),
      })),
    setDraft: (draft) =>
      setState((current) =>
        current.draft === draft && current.restored === null
          ? current
          : { ...current, draft, restored: null }
      ),
    setSelected: (update) =>
      setState((current) => ({ ...current, restored: null, selected: update(current.selected) })),
  };
}
