import { KIND_SIGNS, type KindName } from "./kind-signs";
import { Sign } from "./Sign";
import type { KindValue } from "./types";

const COLOURS = {
  callout: "text-page-issue",
  check: "text-page-check",
  "child-issue": "text-page-child-text",
  comment: "text-page-quiet",
  component: "text-page-issue",
  conclusion: "text-page-issue",
  decision: "text-page-decision",
  document: "text-page-issue",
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
} as const satisfies Readonly<Record<KindName, string>>;

export interface KindProps {
  readonly value: KindValue;
  readonly markOnly?: boolean;
  readonly quiet?: boolean;
}

export function Kind({ value, markOnly = false, quiet = false }: KindProps) {
  const colour = quiet ? "text-page-quiet" : COLOURS[value.kind];
  const path = KIND_SIGNS[value.kind];
  if (markOnly) {
    return (
      <Sign
        className={`size-4 shrink-0 ${colour}`}
        data-kind-mark={value.kind}
        name={value.word}
        path={path}
      />
    );
  }
  return (
    <span
      className={`inline-flex items-baseline gap-1 text-xs font-semibold whitespace-nowrap ${colour}`}
    >
      <Sign className="size-3 shrink-0 self-center" data-kind-mark={value.kind} path={path} />
      <span {...value.dataAttributes}>{value.word}</span>
    </span>
  );
}
