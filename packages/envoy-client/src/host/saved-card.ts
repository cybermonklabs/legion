import { setTimeout as delay } from "node:timers/promises";
import { decodeEnvelope, type Envelope } from "@legion/contracts";
import type { RenderInboundResult } from "../delivery";
import { messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import type { HandledIdentity } from "./identity";
import { bound } from "./record-delivery";
import type {
  ConfirmedOutcome,
  DurableEffect,
  OwedPayload,
  PullRequestClose,
  RecordView,
} from "./records";
import type { PullRequestReopen } from "./records-native";

export interface SavedCard {
  readonly identity: HandledIdentity;
  readonly id: string;
  readonly storedAt: number;
  readonly digest: string;
  readonly subject: string;
  readonly project: string;
  readonly from: string | undefined;
  readonly wasNamed: boolean;
  readonly envelope: Envelope;
}

export function savedCardOf({ debt, identity }: OwedPayload): SavedCard | undefined {
  if (debt.kind !== "card" || debt.handledElsewhere === undefined) return undefined;
  const { from, messageId: id, project, storedAt, wasNamed = false } = debt.handledElsewhere;
  const digest = identity.publicationDigest;
  if (digest === undefined) throw new Error(`the record of message ${id} has no digest`);
  const envelope = decodeEnvelope(debt.raw);
  const { subject } = debt;
  return { identity, id, storedAt, digest, subject, project, from, wasNamed, envelope };
}

export const inConversation = (effect: DurableEffect): ConfirmedOutcome => ({
  kind: "conversation",
  shown: true,
  effect,
});

export const refusedFor = (reason: string): ConfirmedOutcome => ({
  kind: "refused",
  shown: false,
  reason,
  refusal: { kind: "host_refused" },
});

const AGAIN_MS = 5_000;

export function pullRequestCloseShown(rendered: RenderInboundResult): PullRequestClose | undefined {
  const topics = rendered.afterPullRequestCardShown?.();
  const lifecycle = rendered.pullRequestLifecycle;
  return topics === undefined || topics.length === 0 || lifecycle?.action !== "closed"
    ? undefined
    : { key: lifecycle.key, at: lifecycle.at, topics, issuedAt: rendered.envelope?.issued_at };
}

export function pullRequestReopenSeen(
  rendered: RenderInboundResult
): PullRequestReopen | undefined {
  const lifecycle = rendered.pullRequestLifecycle;
  if (lifecycle?.action !== "reopened") return undefined;
  const { key, at, eventId } = lifecycle;
  return { key, at, eventId };
}

function pendingPullRequestCloses({ records }: RecordView): ReadonlyMap<string, PullRequestClose> {
  const pending = new Map<string, PullRequestClose>();
  const reopened = new Map<string, number>();
  const seen = new Set<string>();
  for (const { record } of records) {
    if (record?.kind === "completion") {
      const close = record.payload.pullRequestClose;
      if (close !== undefined && (reopened.get(close.key) ?? -Infinity) < close.at)
        pending.set(record.id, close);
    } else if (record?.kind === "native-session") {
      const { pullRequestCloseDone: done, pullRequestReopened: reopen } = record.payload;
      const close = record.payload.importedPullRequestClose;
      if (close !== undefined && (reopened.get(close.key) ?? -Infinity) < close.at)
        pending.set(record.id, close);
      if (done !== undefined) pending.delete(done);
      if (reopen === undefined || (reopen.eventId !== undefined && seen.has(reopen.eventId)))
        continue;
      if (reopen.eventId !== undefined) seen.add(reopen.eventId);
      reopened.set(reopen.key, Math.max(reopened.get(reopen.key) ?? -Infinity, reopen.at));
      for (const [id, close] of pending) {
        if (close.key === reopen.key && close.at <= reopen.at) pending.delete(id);
      }
    }
  }
  return pending;
}

export type EndPullRequestFollows = (
  topics: readonly string[],
  closedAt: number | undefined,
  isPending: () => Promise<boolean>
) => Promise<void>;

export async function retryUnsavedPullRequestRemoval(
  end: () => Promise<void>,
  isActive: () => boolean
): Promise<void> {
  for (let attempt = 0; isActive(); attempt++) {
    try {
      await end();
      return;
    } catch (error) {
      if (attempt === 5) throw error;
      await delay(Math.min(1_000 * 2 ** attempt, 8_000), undefined, { ref: false });
    }
  }
}

export function retryPullRequestCloses(
  end: EndPullRequestFollows | undefined,
  clock: NativeClock,
  signal: AbortSignal,
  saveDone: (id: string) => Promise<void>,
  readView: () => Promise<RecordView>,
  log: (line: string) => void
): (view: RecordView) => void {
  const running = new Set<string>();
  if (end === undefined) return () => undefined;
  return (view) => {
    for (const [id, close] of pendingPullRequestCloses(view)) {
      if (running.has(id) || signal.aborted) continue;
      running.add(id);
      const isPending = async () => pendingPullRequestCloses(await readView()).has(id);
      const retry = async () => {
        while (!signal.aborted) {
          try {
            if (!(await isPending())) return;
            signal.throwIfAborted();
            await end(close.topics, close.issuedAt, isPending);
            signal.throwIfAborted();
            await saveDone(id);
            return;
          } catch (error) {
            if (signal.aborted) return;
            log(`envoy: the follows of a closed pull request stay: ${messageFor(error)}`);
          }
          const { promise, resolve } = Promise.withResolvers<void>();
          const cancel = clock.setTimer(AGAIN_MS, resolve);
          await bound(promise, signal).finally(cancel);
        }
      };
      void retry()
        .catch(() => undefined)
        .finally(() => running.delete(id));
    }
  };
}
