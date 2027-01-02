import { rfc3339Millis } from "./rfc3339";
import type { EnvoyGapKey } from "./transport";

export const RelayHeader = {
  /**
   * The subject the relay shows the message under: the one the stream stored it on, or the session's
   * agent subject for a copy on a per-session form.
   */
  subject: "Envoy-Subject",
  streamSeq: "Envoy-Stream-Seq",
  streamID: "Envoy-Stream-Id",
  delivered: "Envoy-Delivered",
  storedAt: "Envoy-Stored-At",
  gap: "Envoy-Gap",
  gapStreamID: "Envoy-Gap-Stream-Id",
  gapStreamSeq: "Envoy-Gap-Stream-Seq",
  probe: "Envoy-Probe",
  scopeSubject: "Envoy-Scope-Subject",
  firstHandling: "Envoy-First-Handling",
  firstHandlingReply: "Envoy-First-Handling-Reply",
  controllerDeliveryEpoch: "Envoy-Controller-Delivery-Epoch",
  controllerFeedReceipt: "Envoy-Controller-Feed-Receipt",
} as const;

export interface RelayHeaders {
  get(name: string): string | null | undefined;
}

export interface RelayMessage {
  readonly data: Uint8Array | string;
  readonly headers?: RelayHeaders | undefined;
  readonly reply?: string | undefined;
}

export interface RelayFrame {
  readonly subject: string;
  readonly scopeSubject?: string | undefined;
  readonly streamSeq: number;
  readonly streamID: string;
  readonly delivered: number;
  readonly storedAt: string;
  readonly storedAtMs: number;
  readonly gap: boolean;
  readonly gapKey?: EnvoyGapKey;
  readonly data: string;
  readonly reply: string;
  readonly firstHandlingEpoch?: string | undefined;
  readonly firstHandlingReply?: string | undefined;
  readonly controllerDeliveryEpoch?: string;
  readonly controllerFeedReceipt?: true;
  readonly controllerFeedReceiptMachine?: string | undefined;
}

type DecodedRelayFrame = { readonly frame: RelayFrame } | { readonly error: string };

const decoder = new TextDecoder();
const DECIMAL = /^[0-9]+$/;

function positiveInteger(text: string | null | undefined): number | undefined {
  if (text === null || text === undefined || !DECIMAL.test(text)) return undefined;
  const value = Number(text);
  return Number.isSafeInteger(value) && value > 0 ? value : undefined;
}

export function decodeRelayFrame(message: RelayMessage): DecodedRelayFrame {
  const reply = message.reply ?? "";
  if (reply === "") return { error: "no reply subject" };
  const headers = message.headers;
  if (headers === undefined) return { error: "no headers" };
  const subject = headers.get(RelayHeader.subject) ?? "";
  if (subject === "") return { error: `no ${RelayHeader.subject}` };
  const streamSeq = positiveInteger(headers.get(RelayHeader.streamSeq));
  if (streamSeq === undefined) return { error: `bad ${RelayHeader.streamSeq}` };
  const streamID = headers.get(RelayHeader.streamID) ?? "";
  if (streamID === "") return { error: `no ${RelayHeader.streamID}` };
  const delivered = positiveInteger(headers.get(RelayHeader.delivered));
  if (delivered === undefined) return { error: `bad ${RelayHeader.delivered}` };
  const storedAt = headers.get(RelayHeader.storedAt) ?? "";
  const storedAtMs = rfc3339Millis(storedAt);
  if (storedAtMs === undefined) return { error: `bad ${RelayHeader.storedAt}` };
  const scopeSubject = headers.get(RelayHeader.scopeSubject) || undefined;
  const firstHandlingEpoch = headers.get(RelayHeader.firstHandling) || undefined;
  const receipt = headers.get(RelayHeader.controllerFeedReceipt);
  const receiptMachine = receipt?.startsWith("2:") ? receipt.slice(2) : undefined;
  const firstHandlingReply = headers.get(RelayHeader.firstHandlingReply) || undefined;
  const controllerDeliveryEpoch = headers.get(RelayHeader.controllerDeliveryEpoch) || undefined;
  const gapStreamID = headers.get(RelayHeader.gapStreamID) || undefined;
  const gapStreamSeq = headers.get(RelayHeader.gapStreamSeq) || undefined;
  const told = headers.get(RelayHeader.gap) === "true";
  const sequence = positiveInteger(gapStreamSeq);
  const gapKey: EnvoyGapKey | undefined =
    told && gapStreamID !== undefined && sequence !== undefined
      ? { stream_id: gapStreamID, sequence }
      : undefined;
  const gap = told || gapStreamID !== undefined || gapStreamSeq !== undefined;
  return {
    frame: {
      subject,
      ...(scopeSubject === undefined ? {} : { scopeSubject }),
      streamSeq,
      streamID,
      delivered,
      storedAt,
      storedAtMs,
      gap,
      ...(gapKey === undefined ? {} : { gapKey }),
      data: typeof message.data === "string" ? message.data : decoder.decode(message.data),
      reply,
      ...(firstHandlingEpoch === undefined ? {} : { firstHandlingEpoch }),
      ...(firstHandlingReply === undefined ? {} : { firstHandlingReply }),
      ...(controllerDeliveryEpoch === undefined ? {} : { controllerDeliveryEpoch }),
      ...(receipt === "1" ? { controllerFeedReceipt: true } : {}),
      ...(receiptMachine ? { controllerFeedReceiptMachine: receiptMachine } : {}),
    },
  };
}
