import type { SessionLiveGap, SessionMailCopy } from "@legion/contracts/envoy-native";
import { hexId } from "./hex-id";

export interface Threshold {
  readonly log_id: string;
  readonly list_seq: bigint;
  readonly write: string;
}

export const thresholdOf = (log_id: string, list_seq: bigint): Threshold => ({
  log_id,
  list_seq,
  write: hexId("list", log_id, list_seq),
});

export class ListStage {
  threshold: Threshold | undefined;
  log: string;
  isDue = false;

  constructor(first: Threshold) {
    this.threshold = first;
    this.log = first.log_id;
  }

  newRights(): void {
    this.threshold = undefined;
    this.isDue = true;
  }

  hearsLog(log: string): void {
    if (this.threshold !== undefined && this.threshold.log_id !== log) this.isDue = true;
  }

  stores(own: Threshold): void {
    if (this.threshold?.log_id !== own.log_id) this.threshold = own;
    this.log = own.log_id;
    this.isDue = false;
  }

  counts(copy: SessionMailCopy | SessionLiveGap): boolean {
    return (
      copy.kind !== "gap" &&
      this.threshold !== undefined &&
      copy.log_id === this.threshold.log_id &&
      (copy.list_seq ?? 0n) >= this.threshold.list_seq
    );
  }
}
