import { useRef, useState } from "react";

import { refusedOutright } from "../../api/client";
import { planSizeWords } from "../../api/waiting-plans";
import { newSendKey } from "../../lib/send-key";
import type { RunContext } from "../going/plan-card/run-api";
import { type ChangeRun, startChangeRun } from "../going/plan-card/run-api";
import type { ApprovalMode } from "../going/RunControls";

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

export type FilingWrite = Omit<NewIssueWrite, "key">;

export interface Filing {
  readonly busy: boolean;
  readonly send: (
    write: FilingWrite,
    key?: string
  ) => Promise<{ readonly id: string; readonly write: FilingWrite }> | undefined;
}

export function useFiling(file: FileNewIssue = fileNewIssue): Filing {
  const kept = useRef<
    { readonly key: string; readonly lost: boolean; readonly write: FilingWrite } | undefined
  >(undefined);
  const flying = useRef(false);
  const [busy, setBusy] = useState(false);
  const send = (asked: FilingWrite, given?: string) => {
    if (flying.current) return undefined;
    const before = kept.current;
    const replay =
      given === undefined &&
      before?.lost === true &&
      before.write.login === asked.login &&
      before.write.words === asked.words
        ? before
        : undefined;
    const write = replay?.write ?? asked;
    const key = given ?? replay?.key ?? newSendKey();
    const lost = replay !== undefined;
    kept.current = { key, lost, write };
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
        return { ...started, write };
      },
      (error: unknown) => {
        if (!refusedOutright(error)) kept.current = { key, lost: true, write };
        else if (!lost) kept.current = undefined;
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

export function leftOut(steps: readonly string[]): readonly string[] {
  return steps.filter((step) => step.startsWith(LEFT_OUT));
}
