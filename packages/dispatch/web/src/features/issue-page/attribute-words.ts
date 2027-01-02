import type { CheckWhen } from "@legion/contracts";

export const CHECK_WHEN_TEXT = Object.freeze({
  after_merge: "after the merge",
  before_merge: "before the merge",
  default_branch: "on the default branch",
} as const satisfies Record<CheckWhen, string>);

export function checkWhenWords(when: string): string {
  const words: Readonly<Record<string, string>> = CHECK_WHEN_TEXT;
  return Object.hasOwn(words, when) ? (words[when] ?? when) : when;
}

export const BLOCK_ATTRIBUTE_TEXT = Object.freeze({
  about: "about",
  agent: "agent",
  answer: "answer",
  answered_at: "answered at",
  answered_by: "answered by",
  attests: "attests",
  base: "written against version",
  branches: "branches",
  ci_check: "CI check",
  ci_repo: "CI repository",
  copied_from: "copied from",
  copied_from_document: "copied from document",
  decided_by: "decided by",
  difference: "difference",
  docs: "documents",
  fixes_defect: "fixes defect",
  from_ask: "from question",
  invalid: "problem",
  issue: "source workflow",
  job: "job",
  joins: "joins",
  kept_by: "kept by",
  kept_text_sum: "sum of the kept words",
  kind: "kind",
  merges: "merges",
  model: "model",
  multiple: "more than one answer",
  name: "name",
  needs: "needs",
  negative_control: "negative control",
  no_statement: "no statement",
  owner: "task owner",
  parent: "stands under",
  procedure: "procedure",
  program: "program",
  pull_request: "pull request",
  removes: "removes",
  replaced: "replaced",
  role: "role",
  run: "run",
  runner: "runner",
  selected: "selected",
  selector: "selector",
  serves: "serves",
  shaped: "shaped",
  size: "size",
  skills: "skills",
  state: "state",
  statement: "statement",
  steps: "steps",
  subject: "subject",
  supports: "supports",
  surface: "surface",
  time_limit: "time limit",
  title: "title",
  type: "type",
  uncertainty: "uncertainty",
  uncertainty_reason: "why unsure",
  under: "under",
  urgency: "urgency",
  when: "when",
  workspace: "workspace",
} as const);

export function attributeLabel(name: string): string {
  const labels: Readonly<Record<string, string>> = BLOCK_ATTRIBUTE_TEXT;
  return labels[name] ?? name.replaceAll("_", " ");
}
