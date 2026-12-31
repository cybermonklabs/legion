import {
  inboundTimestamp,
  type RenderInboundResult,
  senderLabel,
} from "@legion/envoy-client/delivery"

export const CHANNEL_INBOX_LIMIT = 50

export interface ChannelInboxEntry {
  readonly event_id: string
  readonly at: string
  readonly from: string
  readonly summary: string
}

export function channelInboxEntry(
  envelope: NonNullable<RenderInboundResult["envelope"]>,
): ChannelInboxEntry {
  return {
    event_id: envelope.event_id ?? "unknown",
    at: inboundTimestamp(envelope.issued_at),
    from: senderLabel(envelope),
    summary: envelope.payload_summary ?? "unknown",
  }
}
