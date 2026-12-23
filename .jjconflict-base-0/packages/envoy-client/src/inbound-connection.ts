import type { DebugEvents, Events } from "nats";
import type { RelayHeaders } from "./relay-frame";

export interface InboundMessage {
  readonly subject: string;
  readonly data: Uint8Array;
  readonly reply?: string;
  readonly headers?: RelayHeaders;
}

export interface InboundSubscription extends AsyncIterable<InboundMessage> {
  unsubscribe(): void;
}

export interface InboundStatus {
  readonly type: `${Events}` | `${DebugEvents}`;
}

export interface InboundConnection {
  subscribe(subject: string): InboundSubscription;
  publish(subject: string, data?: Uint8Array): void;
  flush(): Promise<void>;
  isClosed(): boolean;
  drain(): Promise<void>;
  close(): Promise<void>;
  status(): AsyncIterable<InboundStatus>;
  closed(): Promise<unknown>;
}
