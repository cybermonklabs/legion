import type { PriorityValue, UrgencyLevel } from "./types";

export interface PriorityProps {
  value: PriorityValue;
  className?: string;
}

/** The priority mark, its level and, when inherited, the source key; urgency remains separate. */
export function Priority({ value, className }: PriorityProps) {
  const tone =
    value.level === 0 ? "text-danger" : value.level === 1 ? "text-text" : "text-text-muted";
  return (
    <span
      className={["inline-flex items-center gap-1 type-meta tabular-nums", tone, className]
        .filter(Boolean)
        .join(" ")}
    >
      <svg
        aria-hidden="true"
        className={`size-4 shrink-0 ${tone}`}
        viewBox="0 0 16 16"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        {value.level === 0 ? (
          <path d="m8 1.5 6.5 6.5L8 14.5 1.5 8 8 1.5ZM8 5v3M8 10.5v.1" />
        ) : value.level === null ? (
          <path d="M3 8h10" />
        ) : (
          <>
            <path d="M3 12V9M7 12V6" />
            {value.level <= 2 && <path d="M11 12V3" />}
            {value.level === 1 && <path d="m9 5 2-2 2 2" />}
          </>
        )}
      </svg>
      <span>{value.level === null ? "No priority" : `P${value.level}`}</span>
      {value.inheritedFrom && <span className="text-text-muted">({value.inheritedFrom})</span>}
    </span>
  );
}

const urgencyForms: Readonly<Record<UrgencyLevel, { word: string; className: string }>> = {
  blocking: { word: "Blocking", className: "text-danger" },
  high: { word: "High", className: "text-text" },
  medium: { word: "Medium", className: "text-text-muted" },
  low: { word: "Low", className: "text-text-muted" },
};

export interface UrgencyProps {
  value: UrgencyLevel;
  className?: string;
  dataAttributes?: Readonly<Record<`data-${string}`, string>>;
}

/** The host draws urgency in its own place, never as a substitute for issue priority. */
export function Urgency({ value, className, dataAttributes }: UrgencyProps) {
  const descriptor = urgencyForms[value];
  return (
    <span
      {...dataAttributes}
      className={["type-meta", descriptor.className, className].filter(Boolean).join(" ")}
    >
      {descriptor.word}
    </span>
  );
}
