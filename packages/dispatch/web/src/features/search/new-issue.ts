import type { RunContext } from "../going/plan-card/run-api";
import { type ChangeRun, startChangeRun } from "../going/plan-card/run-api";

export interface NewIssueWrite {
  readonly context: RunContext;
  readonly key: string;
  readonly login: string | undefined;
  readonly words: string;
}

export const LEFT_OUT = "Left out:";

/** Starts the run that files one new issue from the words, and answers its id. */
export function fileNewIssue({
  context,
  key,
  login,
  words,
}: NewIssueWrite): Promise<{ readonly id: string }> {
  return startChangeRun({ context, key, kind: "new_issue", line: "file", words }, login);
}

/** The issue the filing run made, "" while it has made none. */
export function filedIssue(run: ChangeRun | undefined, said: string): string {
  if (said !== "") return said;
  const made = (run?.plan?.rows ?? []).find((row) => row.class === "create_plain")?.created;
  return made ?? run?.issues?.[0] ?? "";
}

/** The title the run wrote for the issue it filed, "" where the plan names none. */
export function filedTitle(run: ChangeRun | undefined): string {
  const row = (run?.plan?.rows ?? []).find((plan) => plan.class === "create_plain");
  const title = (row?.after as Readonly<Record<string, unknown>> | null)?.title;
  return typeof title === "string" ? title : "";
}

export function leftOut(steps: readonly string[]): readonly string[] {
  return steps.filter((step) => step.startsWith(LEFT_OUT));
}
