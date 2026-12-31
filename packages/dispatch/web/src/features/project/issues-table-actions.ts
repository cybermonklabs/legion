import { isIssueCloseRefusal } from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { flushSync } from "react-dom";
import {
  ApiError,
  api,
  apiErrorMessage,
  isNoRoute,
  isNotOfferedYet,
  issueClosureRequest,
  issuePatchRequest,
  statusChangeRequest,
  type WriteRequest,
} from "../../api/client";
import { mergeIssue } from "../../api/issue-cache";
import { everyAdvancesIssue, issueListingQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { IssueSummary, StatusChangeInput, UpdateIssueInput } from "../../api/types";
import {
  actionWriteBegins,
  holdHandOff,
  pressOfWrite,
  type WritePress,
} from "../../components/focus-place";
import { issueProject } from "../../lib/issue-key";
import { newSendKey } from "../../lib/send-key";
import { settledWithLimit } from "../../lib/settled";
import {
  dryRunStatusChange,
  isParentStatusConflict,
} from "../issue/parent-status/useParentStatusMove";
import {
  refusedByDispatch,
  retriesUnderItsKey,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { plainWrite, useWrites } from "../writes/write-store";
import { statusText } from "./board-model";
import type { TableAction } from "./issues-table-action-storage";
import { type IssueListing, listingName } from "./issues-table-data";
import { WRITES_IN_FLIGHT } from "./issues-table-limits";
import {
  buildItems,
  type Item,
  mergeMembers,
  queuedInOrder,
  startNextWrites,
} from "./issues-table-model";
import { stepsByWriteKey, tableEpicWrite, useTableRecovery } from "./issues-table-recovery";

interface Patch {
  key: string;
  input: UpdateIssueInput;
}
type Keys = Readonly<Record<string, string>>;
interface Notice {
  kind: "success" | "error";
  text: string;
}
interface DuplicateEpic {
  keys: readonly string[];
  title: string;
  message: string;
}
interface Confirmation {
  title: string;
  body: string;
  changes?: readonly string[];
  confirmLabel: string;
  run: () => void;
  origin?: "bar" | "merge";
}
type Question = Omit<Confirmation, "origin" | "run">;
interface TargetAction {
  readonly lead?: string;
  readonly noun: "merge" | "move";
  readonly origin?: "bar" | "merge";
}
export type EpicNaming =
  | { kind: "new"; keys: readonly string[] }
  | { kind: "rename"; key: string; title: string };

export const ISSUES_NOT_LOADED = "Could not load issues.";

const mergeReason = (into: string, title: string) =>
  `Merged into ${into} (“${title}”) from the issues table.`;

function mergeCloseRefusal(source: string, error: unknown, context = ""): Error {
  const message = apiErrorMessage(error, "The page could not reach Dispatch.");
  const told =
    error instanceof ApiError && error.code === "ISSUE_CLOSED"
      ? `The source epic ${source} is already closed, so the table did not close it: ${message}`
      : `The source epic ${source} remains open: ${context}${message}`;
  return new Error(told, { cause: error });
}

const REOPEN: StatusChangeInput = { status: "in_progress" };

function mustReopen(
  target: Pick<IssueSummary, "status">,
  moving: readonly Pick<IssueSummary, "status">[]
): boolean {
  return target.status === "done" && moving.length > 0;
}

function afreshSteps(record: TableAction): readonly string[] {
  return record.kind === "merge" && record.source !== undefined
    ? ["reopen", record.source]
    : ["reopen"];
}

function resendsStep(record: TableAction): (step: string) => boolean {
  const afresh = afreshSteps(record);
  return (step) => step !== "reason" && !afresh.includes(step);
}

function sourceClosed(current: readonly IssueSummary[], source: string): boolean {
  return current.find((issue) => issue.key === source)?.status === "done";
}

interface ResumableAction {
  describe: (record: TableAction) => string;
  /** Checks, with the list read before Finish resends a refused write, that the action may go on:
   *  false, or a throw, ends Finish before it writes. */
  guard:
    | ((record: TableAction, current: readonly IssueSummary[]) => boolean | Promise<boolean>)
    | null;
  resume: (record: TableAction, current: readonly IssueSummary[]) => Promise<boolean>;
}

export function useIssueTableActions({
  listing,
  issues,
  items,
  clearSelection,
}: {
  listing: IssueListing;
  issues: readonly IssueSummary[];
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
  const [duplicateEpic, setDuplicateEpic] = useState<DuplicateEpic>();
  const [unansweredEpic, setUnansweredEpic] = useState<string>();
  const [naming, setNaming] = useState<EpicNaming>();
  const [confirming, setConfirming] = useState<Confirmation>();
  const actionPress = useRef<WritePress>(null);
  const project = "project" in listing ? listing.project : undefined;
  const recoveryKey = listingName(listing);
  const recovery = useTableRecovery(recoveryKey, (text) =>
    setNotice({ kind: text.startsWith("Changes not saved") ? "error" : "success", text })
  );
  const listAll = () =>
    "project" in listing
      ? api.listIssues({ project: listing.project })
      : everyAdvancesIssue(listing);

  const request = <T>(value: WriteRequest<T>, label: string, issue: string, key: string) => {
    actionWriteBegins(actionPress.current);
    const answer = writes.run({
      kind: plainWrite,
      detail: null,
      key,
      label,
      presentation: "indicator",
      press: actionPress.current,
      request: value,
      target: `issue:${issue}`,
    });
    recovery.watch(key, issue);
    return answer;
  };
  const apply = async (operations: readonly Patch[], id?: string, minted?: Keys) => {
    const sends = operations.map((operation) => ({
      ...operation,
      write: minted?.[operation.key] ?? newSendKey(),
    }));
    if (minted === undefined)
      recovery.record(Object.fromEntries(sends.map(({ key, write }) => [key, write])), id);
    setTaking((current) =>
      operations.every(({ key }) => current.has(key))
        ? current
        : new Set([...current, ...operations.map(({ key }) => key)])
    );
    const results = await settledWithLimit(
      sends,
      WRITES_IN_FLIGHT,
      async ({ key, input, write }) => {
        const answer = await request(
          issuePatchRequest(key, input),
          `Update ${key} from the issues table`,
          key,
          write
        ).catch((error: unknown) => {
          release(key);
          throw error;
        });
        if (answer !== null) mergeIssue(client, answer);
        setMoved((current) => new Set([...current, key]));
        return key;
      }
    );
    const failed = results.flatMap((result, index) =>
      result.status === "rejected"
        ? [{ key: operations[index]?.key ?? "Unknown issue", error: result.reason as unknown }]
        : []
    );
    if (failed.length) {
      const refused: { error: unknown; key: string }[] = [];
      const stopped: { error: SendStoppedError; key: string }[] = [];
      for (const { error, key } of failed) {
        if (error instanceof SendStoppedError) stopped.push({ error, key });
        else refused.push({ error, key });
      }
      const refusedKeys = refused.map(({ key }) => key).join(", ");
      const why = refused[0]?.error;
      const unsaved =
        refused[0] === undefined
          ? ""
          : ` Changes not saved: ${refusedKeys}. ${why instanceof Error ? why.message : String(why)}`;
      const notes = [
        stopped.filter(({ error }) => retriesUnderItsKey(error)),
        stopped.filter(({ error }) => !retriesUnderItsKey(error)),
      ].flatMap((group) => {
        const first = group[0];
        if (first === undefined) return [];
        const keys = group.map(({ key }) => key).join(", ");
        const what = group.length === 1 ? `the change to ${keys}` : `the change to each of ${keys}`;
        return [` ${stoppedWriteNote(what, "saved", { method: "PATCH", stopped: first.error })}`];
      });
      const unconfirmed = notes.join("");
      const saved = `${operations.length - failed.length} of ${operations.length} changes saved.`;
      throw new Error(
        `${saved}${unsaved}${unconfirmed} Retry each failed change in Pending changes.`,
        { cause: (stopped[0] ?? refused[0])?.error }
      );
    }
    return operations.map(({ key }) => key);
  };
  const perform = async (
    said: string,
    sends: readonly string[],
    action: () => Promise<readonly string[] | undefined>,
    {
      duplicate,
      press = pressOfWrite(),
    }: {
      readonly duplicate?: (error: ApiError) => void;
      readonly press?: WritePress;
    } = {}
  ) => {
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
      if (error instanceof ApiError && error.code === "POSSIBLE_DUPLICATE" && duplicate)
        duplicate(error);
      else
        setNotice({ kind: "error", text: error instanceof Error ? error.message : String(error) });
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
  const titleOf = (key: string) => issues.find((issue) => issue.key === key)?.title ?? key;
  const named = (keys: readonly string[]) =>
    keys.length === 1 ? `${keys[0]} “${titleOf(keys[0] ?? "")}”` : `${keys.length} issues`;
  const openSelected = (keys: readonly string[]) =>
    keys.filter((key) => issues.some((issue) => issue.key === key && issue.status !== "done"));
  const skippedClosed = (count: number) =>
    count ? ` Skipped ${count} closed ${count === 1 ? "issue" : "issues"}.` : "";
  const canBegin = () => {
    if (!recovery.current.current) return true;
    setNotice({
      kind: "error",
      text: "Finish or Dismiss the interrupted action before starting another one.",
    });
    return false;
  };
  const listed = (keys: readonly string[]) => issues.filter((issue) => keys.includes(issue.key));
  const reopenEpic = async (epic: string, id?: string) => {
    const write = newSendKey();
    recovery.record({ reopen: write }, id);
    try {
      const answer = await request(
        statusChangeRequest(epic, REOPEN),
        `Reopen ${epic} from the issues table`,
        epic,
        write
      );
      if (answer !== null) mergeIssue(client, answer.issue);
    } catch (error) {
      const what = `the reopen of ${epic}`;
      const why =
        error instanceof SendStoppedError
          ? id === undefined
            ? `${stoppedWriteNote(what, "made", { method: "POST", stopped: error })} Retry it in Pending changes.`
            : stoppedWriteNote(what, "made", {
                anew: `Finish the interrupted action: it reads ${epic} again, and moves no issue under it while it is done.`,
              })
          : error instanceof Error
            ? error.message
            : String(error);
      throw new Error(`No issue moved to ${epic}. ${why}`, { cause: error });
    }
  };
  const targetQuestion = async (
    target: string,
    rows: readonly IssueSummary[],
    action: TargetAction
  ): Promise<Question | undefined> => {
    const answer = await dryRunStatusChange(client, target, REOPEN);
    if (!mustReopen(answer.issue, rows)) return undefined;
    const { key, title } = answer.issue;
    return {
      title: `Reopen ${key} too?`,
      body: [
        action.lead,
        `The epic ${key} “${title}” is done. A done epic holds no open issue.`,
        `Before the ${action.noun}, Dispatch makes these changes:`,
      ]
        .filter((sentence) => sentence !== undefined)
        .join(" "),
      changes: (answer.changed ?? []).map((entry) => {
        const moves = `moves to ${statusText(entry.status)}`;
        if (entry.key === key) return `${key} “${title}” ${moves}`;
        const known = issues.find((issue) => issue.key === entry.key)?.title;
        const issue = known === undefined ? entry.key : `${entry.key} “${known}”`;
        return `${issue}, above ${key}, ${moves}`;
      }),
      confirmLabel: "Reopen it too",
    };
  };
  const askTarget = (
    target: string,
    moving: readonly string[],
    action: TargetAction,
    go: (reopen: boolean, press?: WritePress) => void
  ) => {
    const rows = listed(moving);
    const held = issues.find((issue) => issue.key === target);
    if (held === undefined ? rows.length === 0 : !mustReopen(held, rows)) {
      go(false);
      return;
    }
    const press = pressOfWrite();
    setBusy(true);
    setNotice(undefined);
    setTaking(new Set(moving));
    targetQuestion(target, rows, action).then(
      (question) => {
        setBusy(false);
        if (question === undefined) go(false, press);
        else setConfirming({ ...question, origin: action.origin, run: () => go(true) });
      },
      (error: unknown) => {
        setBusy(false);
        setNotice({
          kind: "error",
          text: `Nothing moved: Dispatch could not check ${target}. ${apiErrorMessage(error, "The page could not reach Dispatch.")}`,
        });
      }
    );
  };
  const goOnFinish = (record: TableAction): boolean => {
    if (!recovery.active(record.id)) return false;
    recovery.discard(record.id, afreshSteps(record));
    return true;
  };
  const moveTo = (keys: readonly string[], epic: string | null) => {
    const open = openSelected(keys);
    const skipped = skippedClosed(keys.length - open.length);
    if (!open.length) {
      const answered = holdHandOff();
      setNotice({ kind: "error", text: `Only open issues can change epic.${skipped}` });
      answered();
      return;
    }
    const said =
      (epic === null
        ? `Took ${named(open)} out of ${open.length === 1 ? "its epic" : "their epics"}.`
        : `Moved ${named(open)} to the epic “${titleOf(epic)}”.`) + skipped;
    const move = (reopen: boolean, press?: WritePress) =>
      void perform(
        said,
        open,
        async () => {
          if (reopen && epic !== null) await reopenEpic(epic);
          return apply(open.map((key) => ({ key, input: { parent: epic } })));
        },
        { press }
      );
    if (epic === null) move(false);
    else askTarget(epic, open, { noun: "move", origin: "bar" }, move);
  };
  const runStartNext = async (
    record: TableAction,
    current: readonly Item[],
    failure: (remaining: readonly string[], error: unknown) => string = (_remaining, error) =>
      error instanceof Error ? error.message : String(error)
  ) => {
    const operations = startNextWrites(current, record.keys);
    const minted: Keys = Object.fromEntries(operations.map(({ key }) => [key, newSendKey()]));
    recovery.record(minted, record.id);
    for (const [index, operation] of operations.entries()) {
      if (!recovery.active(record.id)) return false;
      try {
        await apply([operation], record.id, minted);
      } catch (error) {
        throw new Error(
          failure(
            operations.slice(index).map(({ key }) => key),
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
    const record = recovery.begin({ kind: "startNext", keys: queued });
    void perform(
      `${named(queued)} now ${queued.length === 1 ? "starts" : "start"} next.`,
      queued,
      async () => {
        const ran = await runStartNext(record, items, (remaining, error) => {
          const stopped = error instanceof Error && error.cause instanceof SendStoppedError;
          const unmoved = stopped ? remaining.slice(1) : remaining;
          const why = error instanceof Error ? error.message : String(error);
          return unmoved.length === 0 ? why : `Did not move up: ${unmoved.join(", ")}. ${why}`;
        });
        if (!ran) return undefined;
        recovery.dismiss();
        return queued;
      }
    );
  };
  const startNext = (keys: readonly string[], confirmFirst = false) => {
    if (!canBegin()) return;
    const queued = queuedInOrder(items, keys);
    if (confirmFirst && queued.length) {
      setConfirming({
        title: "Start these next?",
        body: `${queued.length} issues move to the head of Legion's queue, one write each.`,
        confirmLabel: "Start next",
        origin: "bar",
        run: () => runQueued(queued),
      });
      return;
    }
    runQueued(queued);
  };
  const newEpic = async (
    keys: readonly string[],
    {
      force = false,
      title: chosenTitle,
    }: {
      readonly force?: boolean;
      readonly title?: string;
    } = {}
  ) => {
    if (project === undefined || unansweredEpic || !canBegin()) return;
    const open = openSelected(keys);
    const skipped = skippedClosed(keys.length - open.length);
    if (!open.length) {
      setNotice({
        kind: "error",
        text: `Select at least one open issue before creating an epic.${skipped}`,
      });
      return;
    }
    if (chosenTitle === undefined) {
      setNaming({ kind: "new", keys: open });
      return;
    }
    const title = chosenTitle.trim();
    if (!title) return;
    setNaming(undefined);
    setDuplicateEpic(undefined);
    const record = recovery.begin({ kind: "newEpic", keys: open });
    const key = newSendKey();
    recovery.record({ create: key }, record.id);
    await perform(
      `Made the epic “${title}” from ${named(open)}.${skipped}`,
      open,
      async () => {
        actionWriteBegins(actionPress.current);
        const creation = writes.run({
          kind: tableEpicWrite,
          detail: recoveryKey,
          key,
          label: `Create epic “${title}”`,
          presentation: "indicator",
          method: "POST",
          write: (bounds) =>
            api.createIssue(
              { project, title, labels: ["epic"], ...(force ? { force: true } : {}) },
              bounds
            ),
        });
        recovery.watch(key, `Create epic “${title}”`);
        const epic = await creation.catch((error: unknown) => {
          throw error instanceof SendStoppedError
            ? new Error(
                `${stoppedWriteNote(`the epic “${title}”`, "made", { method: "POST", stopped: error })} Retry it in Pending changes.`,
                { cause: error }
              )
            : error;
        });
        if (!recovery.active(record.id)) return undefined;
        if (epic === null) {
          setUnansweredEpic(title);
          return undefined;
        }
        mergeIssue(client, epic);
        const changed = await apply(
          open.map((key) => ({ key, input: { parent: epic.key } })),
          record.id
        );
        if (!recovery.active(record.id)) return undefined;
        recovery.dismiss();
        return changed;
      },
      {
        duplicate: (error) => {
          const refused = writes.rows().find((row) => row.key === key);
          if (refused) writes.discard(refused.id);
          recovery.dismiss();
          setDuplicateEpic({ keys, title, message: error.message });
        },
      }
    );
  };
  const renameEpic = (key: string, chosenTitle?: string) => {
    if (chosenTitle === undefined) {
      setNaming({ kind: "rename", key, title: titleOf(key) });
      return;
    }
    const title = chosenTitle.trim();
    setNaming(undefined);
    if (title && title !== titleOf(key))
      void perform(`Renamed the epic to “${title}”.`, [key], () =>
        apply([{ key, input: { title } }])
      );
  };
  const preflightMergeClose = async (source: string) => {
    try {
      await dryRunStatusChange(client, source, { status: "done" });
    } catch (error) {
      if (isParentStatusConflict(error)) return;
      throw mergeCloseRefusal(source, error);
    }
  };

  const refuseHeldClose = async (source: string, current: readonly IssueSummary[]) => {
    const row = current.find((issue) => issue.key === source);
    if (row === undefined || (row.progress.children?.total ?? 0) === 0) return;
    try {
      await dryRunStatusChange(client, source, { status: "done" });
    } catch (error) {
      if (!isParentStatusConflict(error)) {
        const context =
          error instanceof ApiError && isIssueCloseRefusal(error.status, error.code)
            ? ""
            : "Dispatch could not check the issues under it. ";
        throw mergeCloseRefusal(source, error, context);
      }
      const held = (error.issues ?? []).map(
        ({ key, title }) => `${key} “${title}” (project ${issueProject(key)})`
      );
      throw new Error(
        `The source epic ${source} remains open: ${held.join(", ")} still ${held.length === 1 ? "needs" : "need"} to move.`,
        { cause: error }
      );
    }
  };
  const closeMerge = async (
    record: TableAction,
    resumed: boolean,
    current: readonly IssueSummary[]
  ) => {
    const from = record.source;
    const into = record.target;
    if (!from || !into || !recovery.active(record.id)) return;
    await refuseHeldClose(from, current);
    const priorReason = record.reasonBody;
    const legacyReason =
      resumed && (priorReason !== undefined || record.writes.reason !== undefined);
    const alreadySaid =
      legacyReason &&
      (await api.listIssueMessages(from)).some(({ message }) =>
        priorReason === undefined
          ? message.body.startsWith(`Merged into ${into} (`)
          : message.body === priorReason
      );
    if (!recovery.active(record.id)) return;
    if (legacyReason) recovery.discard(record.id, ["reason"]);
    const write = newSendKey();
    recovery.record({ [from]: write }, record.id);
    const reason = alreadySaid ? undefined : mergeReason(into, titleOf(into));
    try {
      const answer = await request(
        issueClosureRequest(from, reason),
        `Close ${from} with the merge reason`,
        from,
        write
      );
      if (answer !== null) mergeIssue(client, answer.issue);
    } catch (error) {
      release(from);
      if (error instanceof SendStoppedError) {
        throw new Error(
          `${stoppedWriteNote(`the close of ${from} with its reason`, "saved", { method: "PUT", stopped: error })} Retry it in Pending changes.`,
          { cause: error }
        );
      }
      if (
        isNoRoute(error) ||
        isNotOfferedYet(error) ||
        (error instanceof ApiError && error.status === 405)
      ) {
        throw mergeCloseRefusal(
          from,
          error,
          "Closing with a merge reason requires a Dispatch server that serves PUT /api/v2/issues/{key}/closure. "
        );
      }
      throw mergeCloseRefusal(from, error);
    }
  };
  const mergeLead = (from: string, into: string, moving: number) =>
    `${moving} open ${moving === 1 ? "issue moves" : "issues move"} from ${from} “${titleOf(from)}” to ${into} “${titleOf(into)}”, and ${from} closes as done.`;
  const askMerge = (from: string, into: string) => {
    if (!canBegin()) return;
    const members = mergeMembers(issues, from);
    const lead = mergeLead(from, into, members.length);
    askTarget(into, members, { lead, noun: "merge", origin: "merge" }, (reopen) => {
      if (reopen) void mergeEpic(from, into, true);
      else
        setConfirming({
          title: "Merge this epic?",
          body: lead,
          confirmLabel: "Merge",
          origin: "merge",
          run: () => void mergeEpic(from, into),
        });
    });
  };
  const mergeEpic = (from: string, into: string, reopen = false) => {
    if (!canBegin()) return;
    const sends = [...mergeMembers(issues, from), from];
    return perform(`Merged “${titleOf(from)}” into “${titleOf(into)}”.`, sends, async () => {
      await preflightMergeClose(from);
      const descendants = await listAll();
      const members = mergeMembers(descendants, from);
      const record = recovery.begin({ kind: "merge", keys: members, source: from, target: into });
      try {
        if (reopen) await reopenEpic(into, record.id);
        await apply(
          members.map((key) => ({ key, input: { parent: into } })),
          record.id
        );
      } catch (error) {
        throw new Error(
          `The source epic ${from} remains open. ${error instanceof Error ? error.message : String(error)}`
        );
      }
      if (!recovery.active(record.id)) return undefined;
      await closeMerge(record, false, await listAll());
      if (!recovery.active(record.id)) return undefined;
      recovery.dismiss();
      return members;
    });
  };
  const adoptionsOf = (record: TableAction, current: readonly IssueSummary[]) =>
    current.filter(
      (issue) =>
        record.keys.includes(issue.key) && issue.status !== "done" && issue.parent !== record.target
    );
  const newEpicGuard = (record: TableAction, current: readonly IssueSummary[]) => {
    if (!record.target) {
      if (record.writes.create === undefined)
        throw new Error(
          "The epic was never created: its creation was discarded. Nothing has been adopted. Dismiss this action and make the epic again."
        );
      if (!recovery.refused(record.id).includes("create"))
        throw new Error(
          "The created epic's key is still unknown. Retry its creation in Pending changes before finishing adoption."
        );
      return goOnFinish(record);
    }
    const epic = current.find((issue) => issue.key === record.target);
    if (!epic || epic.status === "done")
      throw new Error(
        `The created epic ${record.target} is unavailable or closed. The selected issues have not been adopted.`
      );
    return goOnFinish(record);
  };
  const mergeGuard = (record: TableAction, current: readonly IssueSummary[]) => {
    const source = record.source ?? "";
    const into = record.target ?? "";
    const left = sourceClosed(current, source) ? [] : mergeMembers(current, source);
    const resends = resendsStep(record);
    const resent = recovery.refused(record.id).filter(resends);
    const wanted = new Set([...left, ...resent]);
    const moving = current.filter((issue) => issue.status !== "done" && wanted.has(issue.key));
    const target = current.find((issue) => issue.key === into);
    if (moving.length > 0 && (target === undefined || target.status === "done"))
      throw new Error(
        `The target epic ${into} is unavailable or closed. The source epic ${source} remains open, and its issues have not moved to it.`
      );
    return goOnFinish(record);
  };

  const kinds: Record<TableAction["kind"], ResumableAction> = {
    newEpic: {
      describe: (record) =>
        `New epic${record.target ? ` ${record.target}` : ""}: ${record.keys.join(", ")} are not yet adopted. Finish checks which open issues still need to move.`,
      guard: newEpicGuard,
      resume: async (record, current) => {
        if (!newEpicGuard(record, current)) return false;
        await apply(
          adoptionsOf(record, current).map((issue) => ({
            key: issue.key,
            input: { parent: record.target },
          })),
          record.id
        );
        return true;
      },
    },
    startNext: {
      describe: (record) =>
        `Start next: ${record.keys.join(", ")} may still need to move up, in that order.`,
      guard: null,
      resume: async (record, current) => {
        await runStartNext(
          record,
          buildItems(current, () => "")
        );
        return true;
      },
    },
    merge: {
      describe: (record) =>
        `Merge ${record.source} into ${record.target}: remaining open issues, the merge reason and closing the source still need to be checked.`,
      guard: async (record, current) => {
        if (!mergeGuard(record, current)) return false;
        const source = record.source;
        if (source !== undefined && !sourceClosed(current, source))
          await preflightMergeClose(source);
        return true;
      },
      resume: async (record, current) => {
        const source = record.source ?? "";
        if (sourceClosed(current, source)) {
          recovery.discard(record.id, [...afreshSteps(record), "reason"]);
          return true;
        }
        if (!mergeGuard(record, current)) return false;
        const members = mergeMembers(current, source);
        await apply(
          members.map((key) => ({ key, input: { parent: record.target } })),
          record.id
        );
        if (!recovery.active(record.id)) return true;
        const latest = await listAll();
        const remaining = mergeMembers(latest, source);
        if (remaining.length)
          throw new Error(
            `The source epic ${source} remains open: ${remaining.join(", ")} still need to move.`
          );
        await closeMerge(record, true, latest);
        return true;
      },
    },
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
      await recovery.settle(interrupted, () => false, actionPress.current);
      const held = () => (recovery.active(interrupted.id) ? recovery.current.current : undefined);
      const record = held();
      if (!record) return undefined;
      const kind = kinds[record.kind];
      const resend = resendsStep(record);
      const resending = recovery.refused(record.id).some(resend);
      let current: readonly IssueSummary[] | undefined;
      if (kind.guard !== null) {
        current = await listAll();
        if (!held() || !(await kind.guard(record, current))) return undefined;
      }
      const guarded = held();
      if (!guarded) return undefined;
      await recovery.settle(guarded, resend, actionPress.current);
      const settled = held();
      if (!settled) return undefined;
      if (current === undefined || resending) current = await listAll();
      if (!held() || !(await kind.resume(settled, current))) return undefined;
      if (!held()) return undefined;
      recovery.dismiss();
      setUnansweredEpic(undefined);
      return record.keys;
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
    duplicateEpic,
    setDuplicateEpic,
    unansweredEpic,
    dismissUnansweredEpic: () => {
      setUnansweredEpic(undefined);
      recovery.dismiss();
    },
    interrupted,
    interruptedDescription: interrupted && kinds[interrupted.kind].describe(interrupted),
    naming,
    cancelNaming: () => setNaming(undefined),
    confirming,
    cancelConfirming: () => setConfirming(undefined),
    confirmed: () => {
      const waiting = confirming;
      setConfirming(undefined);
      waiting?.run();
    },
    finish,
    dismiss: recovery.dismiss,
    moveTo,
    startNext,
    renameEpic,
    newEpic: project === undefined ? undefined : newEpic,
    mergeEpic: project === undefined ? undefined : askMerge,
  };
}
