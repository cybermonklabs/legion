import { SESSION } from "./bench";
import type { ServiceAnswer, ServiceOrderEvent } from "./service-order-events";
import type { Reader } from "./service-order-lists";
import type { Moment } from "./types";

export interface PendingFloor {
  readonly log_id: string;
  readonly above: bigint;
}

export class PendingWrites {
  floor?: PendingFloor;

  restore(event: ServiceOrderEvent, saved?: PendingFloor): void {
    if (event.kind === "restore" && event.stores.includes("records")) this.floor = saved;
  }

  observe(
    before: Moment,
    after: Moment,
    reader: Reader,
    answer: ServiceAnswer,
    base?: { readonly log_id: string; readonly list_seq: bigint }
  ): string | undefined {
    const { log, records } = before;
    const entries = [log.lists.get(SESSION), records.lists.get(SESSION), reader.row];
    const known = entries.flatMap((entry) => entry?.list.log_id === log.id ? [entry.log_seq] : []);
    if (reader.read.log_id === log.id) known.push(reader.read.log_seq);
    if (base?.log_id === log.id) known.push(base.list_seq);
    const above = known.reduce((a, b) => a > b ? a : b, 0n);
    if (answer.waits && entries.some((entry) => entry !== undefined) && log.last < above)
      this.floor = { log_id: log.id, above: this.floor?.log_id === log.id && this.floor.above > above ? this.floor.above : above };
    const pending = this.floor;
    if (pending === undefined) return;
    if (after.log.id !== pending.log_id || before.log.last >= pending.above) {
      this.floor = undefined;
      return;
    }
    if (answer.gives || answer.absent)
      return `the log is at ${before.log.last}, below pending ${pending.above}, but the call was decided`;
    const prior = before.log.lists.get(SESSION);
    const next = after.log.lists.get(SESSION);
    if (next !== undefined && (prior?.write_id !== next.write_id || prior.log_seq !== next.log_seq))
      return `a list went in at ${next.log_seq} before pending floor ${pending.above} was reached`;
    return;
  }
}
