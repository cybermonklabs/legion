import { Tooltip } from "../ui/Tooltip";
import type { PriorityLevel, PriorityValue, UrgencyLevel } from "./types";

const URGENCY: Readonly<Record<UrgencyLevel, { word: string; tone: string }>> = {
  blocking: { word: "Blocking", tone: "text-danger" },
  high: { word: "High", tone: "text-text" },
  medium: { word: "Medium", tone: "text-text-muted" },
  low: { word: "Low", tone: "text-text-muted" },
};

export interface UrgencyProps {
  readonly value: UrgencyLevel;
  readonly className?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>> | undefined;
}

/** Urgency is a word, not an issue priority. Only Blocking uses red. */
export function Urgency({ value, className, dataAttributes }: UrgencyProps) {
  const { word, tone } = URGENCY[value];
  return (
    <span
      {...dataAttributes}
      className={`shrink-0 text-xs font-semibold ${tone} ${className ?? ""}`}
    >
      {word}
    </span>
  );
}

export function PriorityBars({ level }: { readonly level: PriorityLevel }) {
  const filled = level === null ? 0 : 3 - level;
  return (
    <svg aria-hidden="true" className="size-4 shrink-0" viewBox="0 0 14 14">
      <rect
        className={filled > 0 ? "fill-current" : "fill-border-strong"}
        height="5"
        rx="1"
        width="3"
        x="1"
        y="8"
      />
      <rect
        className={filled > 1 ? "fill-current" : "fill-border-strong"}
        height="8"
        rx="1"
        width="3"
        x="5.5"
        y="5"
      />
      <rect
        className={filled > 2 ? "fill-current" : "fill-border-strong"}
        height="11"
        rx="1"
        width="3"
        x="10"
        y="2"
      />
    </svg>
  );
}

export interface PriorityProps {
  readonly value: PriorityValue;
  /** The fixed Row column shows bars and level; its sibling place draws urgency. */
  readonly compact?: boolean;
  readonly className?: string;
}

/** Priority stays grey at every level. A host can draw urgency here or in its own place. */
export function Priority({ value, compact = false, className }: PriorityProps) {
  const word = value.level === null ? "No priority" : `P${value.level}`;
  const from = value.inheritedFrom;
  const name = from === undefined ? undefined : `${word} · from ${from}`;
  const faceClass = "inline-flex min-w-0 items-center gap-1 text-text-muted";
  const bars = <PriorityBars level={value.level} />;
  const level = <span className="shrink-0 whitespace-nowrap">{word}</span>;
  const face =
    compact && name !== undefined ? (
      <span
        aria-label={name}
        className={faceClass}
        data-design-focus=""
        role="img"
        // biome-ignore lint/a11y/noNoninteractiveTabindex: Keyboard users need this stop to read inherited priority.
        tabIndex={0}
      >
        {bars}
        {level}
      </span>
    ) : (
      <span
        className={faceClass}
        data-design-focus={from === undefined ? undefined : ""}
        tabIndex={from === undefined ? undefined : 0}
      >
        {bars}
        {level}
        {from === undefined || compact ? null : (
          <span className="truncate">{`· from ${from}`}</span>
        )}
      </span>
    );
  return (
    <span
      className={`inline-flex min-w-0 max-w-full items-center gap-1 text-xs tabular-nums ${className ?? ""}`}
    >
      {name === undefined ? face : <Tooltip label={name}>{face}</Tooltip>}
      {value.urgency === undefined || compact ? null : (
        <Urgency value={value.urgency} dataAttributes={value.urgencyDataAttributes} />
      )}
    </span>
  );
}
