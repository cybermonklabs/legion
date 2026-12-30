import type { MessageDeliveryMode } from "@legion/contracts";
import type { MutationKey } from "@tanstack/react-query";

import type { AgentMessageSource } from "../../api/client";
import { beginNamedPress, recordSendPress, registerNamedWrite } from "../../lib/browser-timings";
import { newSendKey } from "../../lib/send-key";
import { TIMING_MARK } from "../../lib/timing-contract";
import { EarlierTryKeptError } from "../writes/keyed-write";
import { type HeldSend, useHeldSends, useHeldSendsTo, useSessionSendLandings } from "./held-sends";

export interface SessionSends {
  readonly pending: readonly HeldSend[];
  readonly send: (
    name: MutationKey,
    body: string,
    delivery: MessageDeliveryMode,
    press?: Event,
    options?: { readonly messageSource?: AgentMessageSource; readonly singleFlight?: boolean }
  ) => void;
  readonly retry: (held: HeldSend) => boolean;
  readonly discard: (held: HeldSend) => void;
  readonly stop: (held: HeldSend) => void;
}

export const NO_SESSION_SENDS: SessionSends = {
  discard: () => {},
  pending: [],
  retry: () => true,
  send: () => {},
  stop: () => {},
};

export function useSessionSends(sessionId: string, landed?: () => void): SessionSends {
  const store = useHeldSends();
  const pending = useHeldSendsTo(sessionId);
  useSessionSendLandings(sessionId, landed);
  return {
    discard: (held) => void store.discard(held.mutationKey),
    pending,
    retry: (held) => store.retry(held.mutationKey),
    send: (name, body, delivery, press, options) => {
      if (options?.singleFlight === true && store.sendingNow(name)) return;
      const sendKey = newSendKey();
      recordSendPress(sessionId, sendKey, press?.timeStamp);
      registerNamedWrite(sendKey, beginNamedPress(TIMING_MARK.liveSend, press));
      try {
        store.send(options?.singleFlight === true ? name : [...name, sendKey], {
          anchor: undefined,
          ask: { multiple: false, options: [], urgency: "med" },
          draft: { body, replacement: "" },
          edit: undefined,
          kind: "comment",
          messageSource: options?.messageSource,
          owner: { kind: "session", sessionId },
          pickedDelivery: delivery,
          plainDelivery: delivery,
          replyTo: null,
          sendKey,
        });
      } catch (error) {
        if (!(error instanceof EarlierTryKeptError)) throw error;
      }
    },
    stop: (held) => void store.stop(held.mutationKey, held.request),
  };
}
