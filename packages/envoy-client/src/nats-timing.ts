export const NATS_PING_INTERVAL_MS = 10_000;

export const NATS_DIAL_TIMEOUT_MS = 10_000;

export interface NatsTiming {
  readonly pingIntervalMs: number;
  readonly dialTimeoutMs: number;
}

export const NATS_TIMING: NatsTiming = {
  pingIntervalMs: NATS_PING_INTERVAL_MS,
  dialTimeoutMs: NATS_DIAL_TIMEOUT_MS,
};
