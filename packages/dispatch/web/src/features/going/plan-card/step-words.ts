export type StepKind =
  | "chart"
  | "left"
  | "look"
  | "other"
  | "plan"
  | "read"
  | "review"
  | "search"
  | "write";

export interface RunStep {
  readonly count: number | undefined;
  readonly failed: string | undefined;
  readonly kind: StepKind;
  readonly label: string;
  readonly noun: string | undefined;
}

const SENT_KINDS: Readonly<Record<string, StepKind>> = {
  chart: "chart",
  look: "look",
  read: "read",
  review: "review",
  search: "search",
  write: "write",
};

const LABEL_KINDS: readonly (readonly [RegExp, StepKind])[] = [
  [/^(?:Read|Reading|Listed|Listing|Paged|Paging|Relayed|Relaying)\b/u, "read"],
  [/^(?:Searched|Searching|Checked|Checking|Found|Finding)\b/u, "search"],
  [/^(?:Looked|Looking)\b/u, "look"],
  [/^(?:Counted|Counting)\b/u, "chart"],
  [/^(?:Reviewed|Reviewing)\b/u, "review"],
  [/^(?:Wrote|Writing|Took|Taking)\b/u, "plan"],
];

export function stepKind(label: string, sent: string | undefined): StepKind {
  if (/^(?:Left out|Not in this plan):/u.test(label)) return "left";
  const named = sent === undefined ? undefined : SENT_KINDS[sent];
  if (named !== undefined) return named;
  return LABEL_KINDS.find(([pattern]) => pattern.test(label))?.[1] ?? "other";
}

export function stepWords(step: RunStep): string {
  if (step.failed !== undefined) return step.failed;
  if (step.count === undefined || step.noun === undefined) return step.label;
  return `${step.label} · ${step.count} ${step.noun}${step.count === 1 ? "" : "s"}`;
}

function times(count: number): string {
  if (count === 1) return "once";
  return count === 2 ? "twice" : `${count} times`;
}

const KIND_WORDS: readonly (readonly [StepKind, (count: number) => string])[] = [
  ["read", (count) => `read ${count} ${count === 1 ? "item" : "items"}`],
  ["search", (count) => `searched ${times(count)}`],
  ["look", (count) => (count === 1 ? "looked for a way" : `looked for ${count} ways`)],
  ["chart", (count) => `counted ${times(count)}`],
  ["review", () => "reviewed the plan"],
  ["plan", (count) => `wrote ${count} ${count === 1 ? "draft" : "drafts"}`],
  ["other", (count) => `did ${count} other ${count === 1 ? "step" : "steps"}`],
];

export function didWords(steps: readonly RunStep[], planned = false): readonly string[] {
  const done = steps.filter((step) => step.failed === undefined);
  const failed = steps.length - done.length;
  return [
    ...KIND_WORDS.flatMap(([kind, words]) => {
      const count = done.filter((step) => step.kind === kind).length;
      return count === 0 ? [] : [words(count)];
    }),
    ...(failed === 0 ? [] : [`${failed} failed`]),
    ...(planned ? ["proposed a plan"] : []),
  ];
}

const MINUTE_S = 60;

const HOUR_S = 60 * MINUTE_S;

export function durationWords(seconds: number): string {
  if (seconds < MINUTE_S) return `${seconds} s`;
  if (seconds < HOUR_S) {
    const rest = seconds % MINUTE_S;
    return `${Math.floor(seconds / MINUTE_S)} min${rest === 0 ? "" : ` ${rest} s`}`;
  }
  const minutes = Math.floor((seconds % HOUR_S) / MINUTE_S);
  return `${Math.floor(seconds / HOUR_S)} h${minutes === 0 ? "" : ` ${minutes} min`}`;
}
