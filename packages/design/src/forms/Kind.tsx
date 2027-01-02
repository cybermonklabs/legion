import type { KindName } from "./kind-signs";
import { Sign } from "./Sign";
import type { KindValue } from "./types";

const COLOURS = {
  agent: "text-page-quiet",
  approval: "text-page-question",
  callout: "text-page-issue",
  check: "text-page-check",
  "child-issue": "text-page-child-text",
  comment: "text-page-quiet",
  component: "text-page-issue",
  conclusion: "text-page-issue",
  decision: "text-page-decision",
  document: "text-page-issue",
  file: "text-page-issue",
  handoff: "text-page-issue",
  image: "text-page-issue",
  issue: "text-page-issue",
  message: "text-page-quiet",
  "plan-role": "text-page-step",
  "plan-task": "text-page-step",
  question: "text-page-question",
  reading: "text-page-quiet",
  requirement: "text-page-statement",
  result: "text-page-check",
  thread: "text-page-quiet",
} as const satisfies Readonly<Record<KindName, string>>;

export interface KindProps {
  readonly value: KindValue;
  readonly markOnly?: boolean;
  readonly quiet?: boolean;
}

export function Kind({ value, markOnly = false, quiet = false }: KindProps) {
  const colour = quiet ? "text-page-quiet" : COLOURS[value.kind];
  if (markOnly) {
    return (
      <Sign
        className={`size-4 shrink-0 ${colour}`}
        data-kind-mark={value.kind}
        name={value.word}
        sign={value.kind}
      />
    );
  }
  return (
    <span
      className={`inline-flex items-baseline gap-1 text-xs font-semibold whitespace-nowrap ${colour}`}
    >
      <Sign className="size-3 shrink-0 self-center" data-kind-mark={value.kind} sign={value.kind} />
      <span {...value.dataAttributes}>{value.word}</span>
    </span>
  );
}
