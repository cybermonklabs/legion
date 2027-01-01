import { useRef, useState } from "react";

import { refusedOutright } from "../../api/client";
import { newSendKey } from "../../lib/send-key";
import type { RunContext } from "../going/plan-card/run-api";
import { type ChangeRun, startChangeRun } from "../going/plan-card/run-api";
import type { ApprovalMode } from "../going/RunControls";
import { planSizeWords } from "../inbox/waiting-plans";

export interface NewIssueWrite {
  readonly context: RunContext;
  readonly key: string;
  readonly login: string | undefined;
  readonly mode: ApprovalMode | undefined;
  readonly words: string;
}

export const MAY_HAVE_BEEN_MADE =
  "The issue may have been made: Dispatch did not answer. Try again gives back the filing it made, and files no second one.";

export const LEFT_OUT = "Left out:";

export function fileNewIssue({
  context,
  key,
  login,
  mode,
  words,
}: NewIssueWrite): Promise<{ readonly id: string }> {
  return startChangeRun(
    { context, key, kind: "new_issue", level: "fast", line: "file", mode, words },
    login
  );
}

export type FileNewIssue = typeof fileNewIssue;

export interface Filing {
  readonly busy: boolean;
  // Undefined while a filing is on its way: a second press files nothing.
  readonly send: (
    write: Omit<NewIssueWrite, "key">,
    key?: string
  ) => Promise<{ readonly id: string }> | undefined;
}

// One filing at a time, its send key kept until the server answers it or refuses it outright: a
// Try again after a lost answer sends the same key, and the server gives back the run that key
// made instead of filing a second issue.
export function useFiling(file: FileNewIssue = fileNewIssue): Filing {
  const kept = useRef<{ readonly body: string; readonly key: string } | undefined>(undefined);
  const flying = useRef(false);
  const [busy, setBusy] = useState(false);
  const send = (write: Omit<NewIssueWrite, "key">, given?: string) => {
    if (flying.current) return undefined;
    const body = JSON.stringify([write.context, write.login, write.mode, write.words]);
    const key = given ?? (kept.current?.body === body ? kept.current.key : newSendKey());
    kept.current = { body, key };
    flying.current = true;
    setBusy(true);
    const settle = () => {
      flying.current = false;
      setBusy(false);
    };
    return file({ ...write, key }).then(
      (started) => {
        kept.current = undefined;
        settle();
        return started;
      },
      (error: unknown) => {
        if (refusedOutright(error)) kept.current = undefined;
        settle();
        throw error;
      }
    );
  };
  return { busy, send };
}

export function notFiledYetWords(changes: number): string {
  return `Nothing is filed yet: a plan of ${planSizeWords({ changes, issues: 0 })} waits for your approval.`;
}

export function filedIssue(run: ChangeRun | undefined): string {
  const made = (run?.plan?.rows ?? []).find((row) => row.class === "create_plain")?.created;
  return made ?? run?.issues?.[0] ?? "";
}

export function unfiledReason(run: ChangeRun | undefined): string | undefined {
  const row = (run?.plan?.rows ?? []).find((plan) => plan.class === "create_plain");
  const said = row?.reason ?? run?.stop_reason ?? undefined;
  return said === null || said === "" ? undefined : said;
}

export function filedTitle(run: ChangeRun | undefined): string {
  const row = (run?.plan?.rows ?? []).find((plan) => plan.class === "create_plain");
  const title = (row?.after as Readonly<Record<string, unknown>> | null)?.title;
  return typeof title === "string" ? title : "";
}

export function leftOut(steps: readonly string[]): readonly string[] {
  return steps.filter((step) => step.startsWith(LEFT_OUT));
}
