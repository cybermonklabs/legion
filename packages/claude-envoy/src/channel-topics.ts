import type {
  InboundConnection,
  InboundMessage,
  InboundStatus,
  InboundSubscription,
} from "@legion/envoy-client/inbound-connection"

export type ChannelBrokerMessage = InboundMessage

export type ChannelTopicSubscription = InboundSubscription

export type ChannelConnectionStatus = InboundStatus

export interface ChannelConnection extends InboundConnection {
  readonly carriesUnanswered?: true
}
