import type { RunContext } from "../going/plan-card/run-api";
import { type ChangeRun, startChangeRun } from "../going/plan-card/run-api";
import { planSizeWords } from "../inbox/waiting-plans";
import { issueKeyPattern } from "../refs/page-routes";

export interface NewIssueWrite {
  readonly context: RunContext;
  readonly key: string;
  readonly login: string | undefined;
  readonly words: string;
}

export const LEFT_OUT = "Left out:";

export function fileNewIssue({
  context,
  key,
  login,
  words,
}: NewIssueWrite): Promise<{ readonly id: string }> {
  return startChangeRun(
    { context, key, kind: "new_issue", level: "fast", line: "file", words },
    login
  );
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

export interface ReasonPart {
  readonly at: number;
  readonly issue: boolean;
  readonly text: string;
}

const ISSUE_KEY = new RegExp(`\\b${issueKeyPattern}\\b`, "gu");

export function reasonParts(reason: string): ReasonPart[] {
  const parts: ReasonPart[] = [];
  let at = 0;
  for (const found of reason.matchAll(ISSUE_KEY)) {
    const start = found.index;
    if (start > at) parts.push({ at, issue: false, text: reason.slice(at, start) });
    parts.push({ at: start, issue: true, text: found[0] });
    at = start + found[0].length;
  }
  if (at < reason.length) parts.push({ at, issue: false, text: reason.slice(at) });
  return parts;
}
