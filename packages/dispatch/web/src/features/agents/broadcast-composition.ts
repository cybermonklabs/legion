import type { Agent, MessageDeliveryMode } from "@legion/contracts";
import { type RefObject, useRef, useState } from "react";
import { resetTextareaHistory } from "../../hooks/textarea-history";
import { newSendKey } from "../../lib/send-key";
import { broadcastDelivery, deliveryCapabilities } from "../conversation/delivery";
import type { MentionFieldHandle } from "../conversation/MentionField";
import { retriesUnderItsKey, unseenOf, unseenUnderANewKey } from "../writes/keyed-write";
import type { RestoredBroadcast } from "./broadcast-plan";
import type { BroadcastSend } from "./broadcast-queue";

export interface BroadcastComposition {
  readonly delivery: MessageDeliveryMode | null;
  readonly draft: string;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly restored: RestoredBroadcast | null;
  readonly selected: ReadonlySet<string>;
  readonly sendKey: string;
  readonly setDelivery: (delivery: MessageDeliveryMode) => void;
  readonly setDraft: (draft: string) => void;
  readonly setSelected: (update: (current: ReadonlySet<string>) => ReadonlySet<string>) => void;
  readonly restore: (send: BroadcastSend, refusal: Error) => void;
  readonly sent: () => void;
  readonly pressed: () => void;
}

type CompositionState = Omit<
  BroadcastComposition,
  "field" | "pressed" | "restore" | "sent" | "setDelivery" | "setDraft" | "setSelected"
>;

export function compositionDelivery(
  composition: BroadcastComposition,
  agents: readonly Agent[]
): MessageDeliveryMode {
  return (
    composition.restored?.input.delivery ??
    composition.delivery ??
    broadcastDelivery(
      agents.flatMap((agent) =>
        composition.selected.has(agent.session_id) ? [deliveryCapabilities(agent)] : []
      )
    )
  );
}

export function useBroadcastComposition(): BroadcastComposition {
  const [state, setState] = useState<CompositionState>(() => ({
    delivery: null,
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
      resetTextareaHistory(field.current?.textarea() ?? null, send.input.body);
      setState((current) => ({
        ...current,
        delivery: send.picked ? send.input.delivery : null,
        draft: send.input.body,
        restored: {
          input: send.input,
          ...(retriesUnderItsKey(refusal)
            ? { key: send.key, unseen: unseenOf(refusal) }
            : { key: newSendKey(), unseen: unseenUnderANewKey(refusal) }),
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
    setDelivery: (delivery) => setState((current) => ({ ...current, delivery, restored: null })),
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
