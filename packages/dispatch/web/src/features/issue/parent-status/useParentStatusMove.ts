import type { ISSUE_STATUS_OPTIONS } from "@legion/contracts/dispatch-tools";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";

import {
  ApiError,
  api,
  apiErrorMessage,
  REQUEST_DEADLINE_MS,
  statusChangeRequest,
} from "../../../api/client";
import { mergeIssue } from "../../../api/issue-cache";
import type {
  IssueDetails,
  IssueSummary,
  ParentStatusConflictIssue,
  StatusChangeAnswer,
  StatusChangeEntry,
  StatusChangeInput,
} from "../../../api/types";
import { pressForLaterWrite } from "../../../components/focus-place";
import { newSendKey } from "../../../lib/send-key";
import { statusText } from "../../project/board-model";
import { SendStoppedError, stoppedWriteNote } from "../../writes/keyed-write";
import { useKeyedWrite } from "../../writes/useKeyedWrite";
import { signedInLogin, useWrites } from "../../writes/write-store";

const PARENT_STATUS_CONFLICT = "PARENT_STATUS_CONFLICT";

export function isParentStatusConflict(error: unknown): error is ApiError {
  return error instanceof ApiError && error.status === 409 && error.code === PARENT_STATUS_CONFLICT;
}

export type ParentStatusOption = (typeof ISSUE_STATUS_OPTIONS)[number];

export function issueClosesOverOpenChild(
  issue: Pick<IssueDetails, "children">,
  status: string
): boolean {
  return status === "done" && (issue.children ?? []).some((child) => child.status !== "done");
}

export function cardClosesOverOpenChild(
  issue: Pick<IssueSummary, "progress">,
  status: string
): boolean {
  return status === "done" && cardHasOpenChild(issue);
}

export function cardHasOpenChild(issue: Pick<IssueSummary, "progress">): boolean {
  const children = issue.progress.children;
  return children !== null && children.done < children.total;
}

export function dryRunStatusChange(
  client: QueryClient,
  key: string,
  input: StatusChangeInput
): Promise<StatusChangeAnswer> {
  return api.send(statusChangeRequest(key, { ...input, dry_run: true }), {
    deadlineMs: REQUEST_DEADLINE_MS,
    key: newSendKey(),
    login: signedInLogin(client),
  });
}

export interface StatusPick {
  readonly key: string;
  readonly status: string;
}

export interface StatusMove extends StatusPick {
  readonly refusable: boolean;
  readonly patch: () => unknown;
}

export type StatusMoveEnd =
  | { readonly kind: "patched" }
  | { readonly kind: "changed"; readonly answer: StatusChangeAnswer | null }
  | { readonly kind: "kept" }
  | { readonly kind: "refused"; readonly refusal: unknown }
  | { readonly kind: "busy" };

export type ParentStatusCheck =
  | { readonly state: "checking" }
  | { readonly state: "ready"; readonly changed: readonly StatusChangeEntry[] }
  | { readonly state: "refused"; readonly message: string };

export interface ParentStatusChoice {
  readonly option: ParentStatusOption;
  readonly check: ParentStatusCheck;
}

export interface ParentStatusQuestion extends StatusPick {
  readonly issues: readonly ParentStatusConflictIssue[];
  readonly changed: readonly StatusChangeEntry[];
  readonly choices: readonly ParentStatusChoice[];
  readonly writing: ParentStatusOption | undefined;
  readonly refusal: string | undefined;
  readonly choose: (option: ParentStatusOption) => void;
  readonly close: () => void;
}

export interface ParentStatusMove {
  readonly move: (move: StatusMove) => Promise<StatusMoveEnd>;
  readonly ask: (pick: StatusPick, conflict: ApiError) => Promise<StatusMoveEnd>;
  readonly pending: StatusPick | undefined;
  readonly refusal: unknown;
  readonly question: ParentStatusQuestion | undefined;
}

function choicesFor(issues: readonly ParentStatusConflictIssue[]): readonly ParentStatusOption[] {
  const below = issues.filter(
    (issue) => issue.relation === "child" || issue.relation === "descendant"
  );
  if (below.length === 0) return [];
  return below.every((issue) => issue.relation === "child")
    ? ["include_children", "unlink_children"]
    : ["include_children"];
}

export function optionInput(status: string, option: ParentStatusOption): StatusChangeInput {
  const input: StatusChangeInput = { status };
  input[option] = true;
  return input;
}

interface StatusChangePress {
  readonly key: string;
  readonly input: StatusChangeInput;
}

interface Asking {
  readonly pick: StatusPick;
  readonly issues: readonly ParentStatusConflictIssue[];
  readonly changed: readonly StatusChangeEntry[];
  readonly checks: Readonly<Partial<Record<ParentStatusOption, ParentStatusCheck>>>;
  readonly writing: ParentStatusOption | undefined;
  readonly refusal: string | undefined;
}

function readChangedAgain(client: QueryClient, changed: readonly StatusChangeEntry[]): void {
  for (const entry of changed) {
    void client.invalidateQueries({ queryKey: ["issue", entry.key] });
  }
  if (changed.length > 0) void client.invalidateQueries({ queryKey: ["issues"] });
}

function landStatusChange(client: QueryClient, answer: StatusChangeAnswer | null): void {
  if (answer === null) {
    void client.invalidateQueries({ queryKey: ["issue"] });
  } else {
    mergeIssue(client, answer.issue);
    for (const entry of answer.changed ?? []) {
      void client.invalidateQueries({ queryKey: ["issue", entry.key] });
    }
  }
  void client.invalidateQueries({ queryKey: ["issues"] });
}

function writeRefusal(client: QueryClient, error: unknown): string {
  if (error instanceof SendStoppedError) {
    landStatusChange(client, null);
    return stoppedWriteNote("this status change", "made", {
      anew: "The page reads the issues again.",
    });
  }
  return apiErrorMessage(error, "Could not change the status.");
}

export function useParentStatusMove(): ParentStatusMove {
  const client = useQueryClient();
  const writes = useWrites();
  const [pending, setPending] = useState<StatusPick>();
  const [refusal, setRefusal] = useState<unknown>();
  const [asking, setAsking] = useState<Asking>();
  const busy = useRef(false);
  const checking = useRef<Promise<void> | undefined>(undefined);
  const settle = useRef<((end: StatusMoveEnd) => void) | undefined>(undefined);
  const round = useRef(0);
  const live = useRef(true);
  const change = useKeyedWrite({
    inline: true,
    label: ({ input, key }: StatusChangePress) => `${key} set to ${statusText(input.status)}`,
    target: ({ key }) => `issue:${key}`,
    request: ({ input, key }) => statusChangeRequest(key, input),
  });
  const { mutateAsync: writeChange } = change;

  const checkChoices = useCallback(
    (pick: StatusPick, issues: readonly ParentStatusConflictIssue[]): Asking["checks"] => {
      round.current += 1;
      const at = round.current;
      const options = choicesFor(issues);
      const checked = (option: ParentStatusOption, check: ParentStatusCheck) => {
        if (round.current !== at) return;
        setAsking((current) =>
          current === undefined
            ? current
            : { ...current, checks: { ...current.checks, [option]: check } }
        );
      };
      for (const option of options) {
        dryRunStatusChange(client, pick.key, optionInput(pick.status, option)).then(
          (answer) => checked(option, { changed: answer.changed ?? [], state: "ready" }),
          (error: unknown) =>
            checked(option, {
              message: apiErrorMessage(error, "Dispatch could not check this choice."),
              state: "refused",
            })
        );
      }
      return Object.fromEntries(options.map((option) => [option, { state: "checking" }]));
    },
    [client]
  );

  const open = useCallback(
    (pick: StatusPick, conflict: ApiError): Promise<StatusMoveEnd> => {
      if (!live.current) {
        busy.current = false;
        return Promise.resolve({ kind: "kept" });
      }
      busy.current = true;
      const issues = conflict.issues ?? [];
      setPending(pick);
      setAsking({
        changed: [],
        checks: checkChoices(pick, issues),
        issues,
        pick,
        refusal: undefined,
        writing: undefined,
      });
      const { promise, resolve } = Promise.withResolvers<StatusMoveEnd>();
      settle.current = resolve;
      return promise;
    },
    [checkChoices]
  );

  const end = useCallback((result: StatusMoveEnd) => {
    round.current += 1;
    busy.current = false;
    setPending(undefined);
    setAsking(undefined);
    const resolve = settle.current;
    settle.current = undefined;
    resolve?.(result);
  }, []);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
      if (settle.current !== undefined) end({ kind: "kept" });
    };
  }, [end]);

  const move = useCallback(
    async (next: StatusMove): Promise<StatusMoveEnd> => {
      const pick = { key: next.key, status: next.status };
      const press = pressForLaterWrite();
      const unshow = () => setPending((shown) => (shown === pick ? undefined : shown));
      if (checking.current !== undefined) {
        setPending(pick);
        while (checking.current !== undefined) await checking.current;
        unshow();
      }
      if (busy.current) {
        press.end();
        return { kind: "busy" };
      }
      setRefusal(undefined);
      if (!next.refusable) {
        const patched = press.write(next.patch);
        press.end();
        await patched;
        return { kind: "patched" };
      }
      busy.current = true;
      setPending(pick);
      const checked = Promise.withResolvers<void>();
      checking.current = checked.promise;
      const release = () => {
        checking.current = undefined;
        checked.resolve();
      };
      try {
        await dryRunStatusChange(client, next.key, { status: next.status });
      } catch (error) {
        press.end();
        if (isParentStatusConflict(error)) {
          const asked = open(pick, error);
          release();
          return asked;
        }
        busy.current = false;
        unshow();
        setRefusal(error);
        release();
        return { kind: "refused", refusal: error };
      }
      busy.current = false;
      unshow();
      const patched = press.write(next.patch);
      press.end();
      release();
      await patched;
      return { kind: "patched" };
    },
    [client, open]
  );

  const ask = useCallback(
    (pick: StatusPick, conflict: ApiError): Promise<StatusMoveEnd> => {
      if (busy.current) return Promise.resolve({ kind: "busy" });
      if (!live.current) return Promise.resolve({ kind: "kept" });
      for (const row of writes.rows()) {
        if (row.status === "refused" && row.refusal === conflict) writes.supersede(row.id);
      }
      setRefusal(undefined);
      return open({ key: pick.key, status: pick.status }, conflict);
    },
    [open, writes]
  );

  const choose = (option: ParentStatusOption) => {
    if (asking === undefined || asking.writing !== undefined || asking.refusal !== undefined)
      return;
    if (asking.checks[option]?.state !== "ready") return;
    const { pick } = asking;
    setAsking({ ...asking, writing: option });
    writeChange({ input: optionInput(pick.status, option), key: pick.key }).then(
      (answer) => {
        landStatusChange(client, answer);
        end({ answer, kind: "changed" });
      },
      (error: unknown) => {
        const changed = error instanceof ApiError ? (error.changed ?? []) : [];
        readChangedAgain(client, changed);
        if (isParentStatusConflict(error)) {
          const issues = error.issues ?? [];
          const checks = checkChoices(pick, issues);
          setAsking((current) =>
            current === undefined
              ? current
              : {
                  ...current,
                  changed: [...current.changed, ...changed],
                  checks,
                  issues,
                  writing: undefined,
                }
          );
          return;
        }
        const reason = writeRefusal(client, error);
        setAsking((current) =>
          current === undefined
            ? current
            : {
                ...current,
                changed: [...current.changed, ...changed],
                refusal: reason,
                writing: undefined,
              }
        );
      }
    );
  };

  const close = () => {
    if (asking?.writing !== undefined) return;
    end({ kind: "kept" });
  };

  const question: ParentStatusQuestion | undefined =
    asking === undefined
      ? undefined
      : {
          changed: asking.changed,
          choices: choicesFor(asking.issues).map((option) => ({
            check: asking.checks[option] ?? { state: "checking" },
            option,
          })),
          choose,
          close,
          issues: asking.issues,
          key: asking.pick.key,
          refusal: asking.refusal,
          status: asking.pick.status,
          writing: asking.writing,
        };
  return { ask, move, pending, question, refusal };
}
