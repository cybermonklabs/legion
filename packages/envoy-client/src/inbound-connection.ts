import type { Status } from "@nats-io/nats-core";

export interface InboundMessage {
  readonly subject: string;
  readonly data: Uint8Array;
  readonly reply?: string;
}

export interface InboundSubscription extends AsyncIterable<InboundMessage> {
  unsubscribe(): void;
}

export interface InboundStatus {
  readonly type: Status["type"];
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
