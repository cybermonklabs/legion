import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { flushSync } from "react-dom";
import { api, issuePatchRequest } from "../../api/client";
import { mergeIssue } from "../../api/issue-cache";
import { everyAdvancesIssue, issueListingQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { UpdateIssueInput } from "../../api/types";
import {
  actionWriteBegins,
  holdHandOff,
  pressOfWrite,
  type WritePress,
} from "../../components/focus-place";
import { newSendKey } from "../../lib/send-key";
import { refusedByDispatch, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { plainWrite, useWrites } from "../writes/write-store";
import type { TableAction } from "./issues-table-action-storage";
import { type IssueListing, listingName } from "./issues-table-data";
import { buildItems, type Item, queuedInOrder, startNextWrites } from "./issues-table-model";
import { stepsByWriteKey, useTableRecovery } from "./issues-table-recovery";

interface Patch {
  key: string;
  input: UpdateIssueInput;
  write: string;
}
interface Notice {
  kind: "success" | "error";
  text: string;
}
interface Confirmation {
  title: string;
  body: string;
  confirmLabel: string;
  run: () => void;
}

export const ISSUES_NOT_LOADED = "Could not load issues.";

const messageOf = (error: unknown) => (error instanceof Error ? error.message : String(error));

export function useIssueTableActions({
  listing,
  items,
  clearSelection,
}: {
  listing: IssueListing;
  items: readonly Item[];
  clearSelection: () => void;
}) {
  const client = useQueryClient();
  const writes = useWrites();
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<Notice>();
  const [unsettled, holdThrough] = useReadBound(issueListingQuery(listing).queryKey);
  const [moved, setMoved] = useState<ReadonlySet<string>>(new Set());
  const [taking, setTaking] = useState<ReadonlySet<string>>(new Set());
  const release = (key: string) =>
    setTaking((current) => {
      if (!current.has(key)) return current;
      const kept = new Set(current);
      kept.delete(key);
      return kept;
    });
  const [confirming, setConfirming] = useState<Confirmation>();
  const actionPress = useRef<WritePress>(null);
  const recovery = useTableRecovery(listingName(listing), (text) =>
    setNotice({ kind: text.startsWith("Changes not saved") ? "error" : "success", text })
  );
  const listAll = () =>
    "project" in listing
      ? api.listIssues({ project: listing.project })
      : everyAdvancesIssue(listing);

  const apply = async ({ key, input, write }: Patch) => {
    try {
      actionWriteBegins(actionPress.current);
      const sent = writes.run({
        kind: plainWrite,
        detail: null,
        key: write,
        label: `Update ${key} from the issues table`,
        presentation: "indicator",
        press: actionPress.current,
        request: issuePatchRequest(key, input),
        target: `issue:${key}`,
      });
      recovery.watch(write, key);
      const answer = await sent;
      if (answer !== null) mergeIssue(client, answer);
      setMoved((current) => new Set([...current, key]));
    } catch (error) {
      release(key);
      const unsaved =
        error instanceof SendStoppedError
          ? stoppedWriteNote(`the change to ${key}`, "saved", { method: "PATCH", stopped: error })
          : `Changes not saved: ${key}. ${messageOf(error)}`;
      throw new Error(
        `0 of 1 changes saved. ${unsaved} Retry each failed change in Pending changes.`,
        { cause: error }
      );
    }
  };
  const perform = async (
    said: string,
    sends: readonly string[],
    action: () => Promise<readonly string[] | undefined>
  ) => {
    const press = pressOfWrite();
    const endHold = holdHandOff(press);
    actionPress.current = press;
    setBusy(true);
    setNotice(undefined);
    setMoved(new Set());
    setTaking(new Set(sends));
    let mayHaveChanged = false;
    let answered = false;
    const unwatch = writes.onOutcome((outcome) => {
      if (
        outcome.kind === "landed" ||
        (outcome.kind === "refused" && !refusedByDispatch(outcome.refusal))
      )
        mayHaveChanged = true;
    });
    try {
      const changed = await action();
      if (changed !== undefined) {
        mayHaveChanged = true;
        answered = true;
        setNotice({ kind: "success", text: said });
        setMoved(new Set(changed));
      }
    } catch (error) {
      setNotice({ kind: "error", text: messageOf(error) });
    } finally {
      unwatch();
      if (actionPress.current === press) actionPress.current = null;
      const listed = invalidateWaitingForPaused(client, ["issues"]);
      void client.invalidateQueries({ queryKey: ["issue"] });
      void client.invalidateQueries({ queryKey: ["inbox"] });
      if (mayHaveChanged) await holdThrough(listed, press);
      flushSync(() => {
        if (answered) clearSelection();
        setBusy(false);
      });
      endHold();
    }
  };
  const named = (keys: readonly string[]) => {
    const [key, ...rest] = keys;
    if (key === undefined || rest.length > 0) return `${keys.length} issues`;
    return `${key} “${items.find(({ issue }) => issue.key === key)?.issue.title ?? key}”`;
  };
  const runStartNext = async (
    record: TableAction,
    current: readonly Item[],
    failure: (remaining: readonly string[], error: unknown) => string = (_remaining, error) =>
      messageOf(error)
  ) => {
    const steps = startNextWrites(current, record.keys).map((operation) => ({
      ...operation,
      write: newSendKey(),
    }));
    recovery.record(Object.fromEntries(steps.map(({ key, write }) => [key, write])), record.id);
    for (const [index, step] of steps.entries()) {
      if (!recovery.active(record.id)) return false;
      try {
        await apply(step);
      } catch (error) {
        throw new Error(
          failure(
            steps.slice(index).map(({ key }) => key),
            error
          )
        );
      }
    }
    return recovery.active(record.id);
  };
  const runQueued = (queued: readonly string[]) => {
    if (!queued.length) {
      setNotice({
        kind: "error",
        text: "Only issues waiting in Legion's queue can start next.",
      });
      return;
    }
    if (!startNextWrites(items, queued).length) {
      setNotice({
        kind: "success",
        text: `${named(queued)} already ${queued.length === 1 ? "starts" : "start"} next.`,
      });
      return;
    }
    const record = recovery.begin(queued);
    void perform(
      `${named(queued)} now ${queued.length === 1 ? "starts" : "start"} next.`,
      queued,
      async () => {
        const ran = await runStartNext(record, items, (remaining, error) => {
          const stopped = error instanceof Error && error.cause instanceof SendStoppedError;
          const unmoved = stopped ? remaining.slice(1) : remaining;
          const why = messageOf(error);
          return unmoved.length === 0 ? why : `Did not move up: ${unmoved.join(", ")}. ${why}`;
        });
        if (!ran) return undefined;
        recovery.dismiss();
        return queued;
      }
    );
  };
  const startNext = (keys: readonly string[], confirmFirst = false) => {
    if (recovery.current.current) {
      setNotice({
        kind: "error",
        text: "Finish or Dismiss the interrupted action before starting another one.",
      });
      return;
    }
    const queued = queuedInOrder(items, keys);
    if (confirmFirst && queued.length) {
      setConfirming({
        title: "Start these next?",
        body: `${queued.length} issues move to the head of Legion's queue, one write each.`,
        confirmLabel: "Start next",
        run: () => runQueued(queued),
      });
      return;
    }
    runQueued(queued);
  };
  const finish = () => {
    const interrupted = recovery.current.current;
    if (!interrupted) return;
    const steps = stepsByWriteKey(interrupted.writes);
    const stepOfRow = new Map(
      writes.rows().flatMap((row) => {
        const step = steps.get(row.key);
        return step === undefined ? [] : [[row.id, step] as const];
      })
    );
    const unwatch = writes.onOutcome((outcome) => {
      const step = outcome.kind === "refused" ? stepOfRow.get(outcome.write.id) : undefined;
      if (step !== undefined) release(step);
    });
    void perform("Finished the interrupted action.", interrupted.keys, async () => {
      await recovery.settle(interrupted, actionPress.current);
      if (!recovery.active(interrupted.id)) return undefined;
      const current = buildItems(await listAll(), () => "");
      if (!(await runStartNext(interrupted, current))) return undefined;
      recovery.dismiss();
      return interrupted.keys;
    }).finally(unwatch);
  };
  const interrupted = busy ? undefined : recovery.action;
  return {
    busy,
    notice:
      unsettled === undefined
        ? notice
        : {
            kind: "error" as const,
            text: `${notice === undefined ? "" : `${notice.text} `}${ISSUES_NOT_LOADED} ${unsettled}.`,
          },
    moved,
    leaving: busy || unsettled !== undefined ? (key: string) => taking.has(key) : undefined,
    interrupted,
    interruptedDescription:
      interrupted &&
      `Start next: ${interrupted.keys.join(", ")} may still need to move up, in that order.`,
    confirming,
    cancelConfirming: () => setConfirming(undefined),
    confirmed: () => {
      const waiting = confirming;
      setConfirming(undefined);
      waiting?.run();
    },
    finish,
    dismiss: recovery.dismiss,
    startNext,
  };
}
