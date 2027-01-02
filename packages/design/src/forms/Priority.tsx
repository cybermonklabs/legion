import { Tooltip } from "../ui/Tooltip";
import type { PriorityLevel, PriorityValue, UrgencyLevel } from "./types";

const URGENCY: Readonly<
  Record<UrgencyLevel, { readonly app: string; readonly page: string; readonly word: string }>
> = {
  blocking: { app: "text-danger", page: "text-page-failed", word: "Blocking" },
  high: { app: "text-text", page: "text-page-ink", word: "High" },
  medium: { app: "text-text-muted", page: "text-page-muted", word: "Medium" },
  low: { app: "text-text-muted", page: "text-page-muted", word: "Low" },
};

export interface UrgencyProps {
  readonly value: UrgencyLevel;
  readonly className?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>> | undefined;
  readonly named?: boolean;
  readonly palette?: "app" | "page";
}

export function Urgency({
  value,
  className,
  dataAttributes,
  named = false,
  palette = "app",
}: UrgencyProps) {
  const { [palette]: tone, word } = URGENCY[value];
  return (
    <span
      {...dataAttributes}
      {...(named ? { "aria-label": `Urgency: ${word}`, role: "img" } : {})}
      className={`shrink-0 text-xs font-semibold ${tone} ${className ?? ""}`}
    >
      {word}
    </span>
  );
}

const BARS = [
  { height: 5, x: 1, y: 8 },
  { height: 8, x: 5.5, y: 5 },
  { height: 11, x: 10, y: 2 },
] as const;

const BAR_FILLS = {
  app: { empty: "fill-border-strong", full: "fill-current" },
  page: { empty: "fill-page-hair", full: "fill-page-ink" },
} as const;

export function PriorityBars({
  level,
  palette = "app",
}: {
  readonly level: PriorityLevel;
  readonly palette?: keyof typeof BAR_FILLS;
}) {
  const filled = level === null ? 0 : 3 - level;
  const { empty, full } = BAR_FILLS[palette];
  return (
    <svg aria-hidden="true" className="size-4 shrink-0" viewBox="0 0 14 14">
      {BARS.map(({ height, x, y }, bar) => (
        <rect
          className={bar < filled ? full : empty}
          height={height}
          key={x}
          rx="1"
          width="3"
          x={x}
          y={y}
        />
      ))}
    </svg>
  );
}

export function PriorityMark({ level }: { readonly level: PriorityLevel }) {
  if (level !== 0) return <PriorityBars level={level} palette="page" />;
  return (
    <svg aria-hidden="true" className="size-4 shrink-0" viewBox="0 0 14 14">
      <rect fill="currentColor" height="12" rx="3" width="12" x="1" y="1" />
      <path
        className="stroke-page-paper"
        d="M7 4v3.6M7 9.9v.1"
        strokeLinecap="round"
        strokeWidth="1.8"
      />
    </svg>
  );
}

export interface PriorityProps {
  readonly value: PriorityValue;
  readonly compact?: boolean;
  readonly className?: string;
}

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
