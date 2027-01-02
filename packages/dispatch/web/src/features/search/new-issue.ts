import { useRef, useState } from "react";

import { refusedOutright } from "../../api/client";
import { planSizeWords } from "../../api/waiting-plans";
import { newSendKey } from "../../lib/send-key";
import type { RunContext } from "../going/plan-card/run-api";
import { type ChangeRun, startChangeRun } from "../going/plan-card/run-api";
import type { ApprovalMode } from "../going/RunControls";
import { isKeyOfAnotherRequest } from "../writes/keyed-write";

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

export function modeSentAgain(
  first: ApprovalMode | undefined,
  shown: ApprovalMode | undefined
): ApprovalMode | undefined {
  return shown === "ask" ? shown : first;
}

export interface Filing {
  readonly busy: boolean;
  readonly lost: FilingWrite | undefined;
  readonly send: (
    write: FilingWrite,
    key?: string
  ) => Promise<{ readonly id: string; readonly write: FilingWrite }> | undefined;
}

export class FilingHeld extends Error {
  readonly held: FilingWrite;

  constructor(held: FilingWrite) {
    super("Dispatch already has this filing and ran nothing new.");
    this.held = held;
  }
}

interface KeptFiling {
  readonly first: FilingWrite;
  readonly key: string;
  readonly last: FilingWrite;
  readonly lost: boolean;
}

export function useFiling(file: FileNewIssue = fileNewIssue): Filing {
  const kept = useRef<KeptFiling | undefined>(undefined);
  const [lost, setLost] = useState<FilingWrite | undefined>(undefined);
  const keep = (next: KeptFiling | undefined) => {
    kept.current = next;
    setLost(next?.lost === true ? next.first : undefined);
  };
  const flying = useRef(false);
  const [busy, setBusy] = useState(false);
  const send = (asked: FilingWrite, given?: string) => {
    if (flying.current) return undefined;
    const before = kept.current;
    const replay =
      given === undefined &&
      before?.lost === true &&
      before.first.login === asked.login &&
      before.first.words === asked.words
        ? before
        : undefined;
    const first = replay?.first ?? asked;
    const write =
      replay === undefined ? asked : { ...first, mode: modeSentAgain(first.mode, asked.mode) };
    const key = given ?? replay?.key ?? newSendKey();
    const again = replay !== undefined;
    const other = write.mode === first.mode ? replay?.last : first;
    flying.current = true;
    setBusy(true);
    const settle = () => {
      flying.current = false;
      setBusy(false);
    };
    const post = (body: FilingWrite) => {
      keep({ first, key, last: body, lost: again });
      return file({ ...body, key });
    };
    const filed = (body: FilingWrite) => (started: { readonly id: string }) => {
      keep(undefined);
      settle();
      return { ...started, write: body };
    };
    const failed = (body: FilingWrite, error: unknown) => {
      if (!refusedOutright(error)) keep({ first, key, last: body, lost: true });
      else if (!again) keep(undefined);
      settle();
    };
    return post(write).then(filed(write), (error: unknown) => {
      if (other === undefined || other.mode === write.mode || !isKeyOfAnotherRequest(error)) {
        failed(write, error);
        throw error;
      }
      return post(other).then(filed(other), (lostToo: unknown) => {
        failed(other, lostToo);
        throw new FilingHeld(other);
      });
    });
  };
  return { busy, lost, send };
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
