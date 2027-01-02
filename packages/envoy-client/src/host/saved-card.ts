import { setTimeout as delay } from "node:timers/promises";
import { DELIVERY_DUPLICATE_WINDOW_MS, decodeEnvelope, type Envelope } from "@legion/contracts";
import type { RenderInboundResult } from "../delivery";
import { messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import {
  type PullRequestMemory,
  reopenedAfterClose,
  restorePullRequestChecksEvidence,
} from "../pull-request-view";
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
import { savedFollows } from "./saved-follows";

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
    : {
        key: lifecycle.key,
        at: lifecycle.at,
        topics,
        issuedAt: rendered.envelope?.issued_at,
        ...(lifecycle.merged === true ? { merged: true } : {}),
      };
}

export function pullRequestReopenSeen(
  rendered: RenderInboundResult
): PullRequestReopen | undefined {
  const lifecycle = rendered.pullRequestLifecycle;
  if (lifecycle?.action !== "reopened") return undefined;
  const { key, at, eventId } = lifecycle;
  return { key, at, eventId };
}

export function restorePullRequestChecks(memory: PullRequestMemory, { records }: RecordView): void {
  for (const { record } of records) {
    if (record?.kind !== "completion" || record.payload.pullRequestChecks === undefined) continue;
    restorePullRequestChecksEvidence(memory, record.payload.pullRequestChecks);
  }
}

function pullRequestCloseWork({ records }: RecordView): {
  readonly pending: ReadonlyMap<string, PullRequestClose>;
  readonly restore: ReadonlyMap<
    string,
    { readonly close: PullRequestClose; readonly seenAt: number }
  >;
} {
  const closes = new Map<string, { readonly close: PullRequestClose; readonly seenAt: number }>();
  const ended = new Set<string>();
  const restored = new Set<string>();
  const reopened = new Map<string, number>();
  for (const { record } of records) {
    if (record?.kind === "completion") {
      const close = record.payload.pullRequestClose;
      if (close !== undefined) closes.set(record.id, { close, seenAt: record.recordedAt });
    } else if (record?.kind === "native-session") {
      const {
        pullRequestCloseDone: done,
        pullRequestReopened: reopen,
        pullRequestRestored: again,
      } = record.payload;
      const close = record.payload.importedPullRequestClose;
      if (close !== undefined) closes.set(record.id, { close, seenAt: record.recordedAt });
      if (done !== undefined) ended.add(done);
      if (again !== undefined) restored.add(again);
      if (reopen !== undefined)
        reopened.set(reopen.key, Math.max(reopened.get(reopen.key) ?? -Infinity, reopen.at));
    }
  }
  const latest = new Map<
    string,
    { readonly id: string; readonly close: PullRequestClose; readonly seenAt: number }
  >();
  for (const [id, item] of closes) {
    const { close } = item;
    const previous = latest.get(close.key)?.close;
    if (previous?.merged === true && close.merged !== true) continue;
    if (previous !== undefined && previous.merged === close.merged && previous.at > close.at)
      continue;
    latest.set(close.key, { ...item, id });
  }
  const pending = new Map<string, PullRequestClose>();
  const restore = new Map<string, { readonly close: PullRequestClose; readonly seenAt: number }>();
  for (const { id, close, seenAt } of latest.values()) {
    if (reopenedAfterClose(reopened.get(close.key) ?? -Infinity, close.at, close.merged)) {
      if (!restored.has(id)) restore.set(id, { close, seenAt });
    } else if (!ended.has(id)) pending.set(id, close);
  }
  return { pending, restore };
}

export type RestorePullRequestFollows = (
  topics: readonly { readonly topic: string }[]
) => Promise<void>;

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
  log: (line: string) => void,
  restoration?: {
    readonly restore: RestorePullRequestFollows;
    readonly save: (id: string) => Promise<void>;
  }
): (view: RecordView) => void {
  const running = new Map<string, Promise<void>>();
  const run = (id: string, work: () => Promise<void>): void => {
    if (running.has(id) || signal.aborted) return;
    const retry = async () => {
      while (!signal.aborted) {
        try {
          await work();
          return;
        } catch (error) {
          if (signal.aborted) return;
          log(`envoy: a follow of a pull request could not be updated: ${messageFor(error)}`);
        }
        const { promise, resolve } = Promise.withResolvers<void>();
        const cancel = clock.setTimer(AGAIN_MS, resolve);
        await bound(promise, signal).finally(cancel);
      }
    };
    const settled = Promise.resolve().then(retry);
    running.set(id, settled);
    void settled.catch(() => undefined).finally(() => running.delete(id));
  };
  return (view) => {
    const { pending, restore } = pullRequestCloseWork(view);
    if (end !== undefined)
      for (const [id, close] of pending) {
        const isPending = async () => pullRequestCloseWork(await readView()).pending.has(id);
        run(id, async () => {
          if (!(await isPending())) return;
          signal.throwIfAborted();
          await end(close.topics, close.issuedAt, isPending);
          signal.throwIfAborted();
          await saveDone(id);
        });
      }
    if (restoration !== undefined)
      for (const [id, item] of restore) {
        if (item.seenAt + DELIVERY_DUPLICATE_WINDOW_MS <= clock.now()) continue;
        run(`restore:${id}`, async () => {
          await running.get(id)?.catch(() => undefined);
          const current = await readView();
          const kept = pullRequestCloseWork(current).restore.get(id);
          if (kept === undefined) return;
          const blocked = new Set(savedFollows(current).state?.blockedPullRequestBases);
          signal.throwIfAborted();
          const follows = kept.close.topics.filter((topic) => !blocked.has(topic));
          if (follows.length > 0) await restoration.restore(follows.map((topic) => ({ topic })));
          signal.throwIfAborted();
          await restoration.save(id);
        });
      }
  };
}
