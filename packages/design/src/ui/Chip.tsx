import type { ComponentPropsWithRef } from "react";
import { BAR_FACE, type BarSize, CHOSEN_EDGE, CONTROL_TARGET } from "./control-size";
import { pressOnce } from "./press-once";

export type ChipTone = "danger" | "muted" | "neutral";

const FIELD = "text-left border-transparent bg-surface-muted-strong text-text-muted";

const RESTING = "border-border bg-surface-hover text-ink-muted-strong";

const SELECTED: Readonly<Record<ChipTone, string>> = {
  danger: "border-transparent bg-badge-danger-raised text-badge-danger-ink",
  muted: "border-transparent bg-surface-hover text-text-muted",
  neutral: "border-border-strong bg-surface-muted-strong text-text-muted",
};

export type ChipProps = Omit<
  ComponentPropsWithRef<"button">,
  "aria-disabled" | "aria-pressed" | "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly "aria-disabled"?: boolean;
  readonly field?: string;
  readonly label: string;
  readonly removable?: boolean;
  readonly selected?: boolean;
  readonly size?: BarSize;
  readonly tone?: ChipTone;
};

export function Chip({
  "aria-disabled": held,
  field,
  label,
  onClick,
  onKeyDown,
  removable = false,
  selected,
  size = "comfortable",
  title,
  tone = "neutral",
  ...props
}: ChipProps) {
  const resting = field === undefined ? RESTING : FIELD;
  return (
    <button
      {...props}
      aria-disabled={held}
      aria-pressed={selected}
      className={`${CONTROL_TARGET} any-pointer-coarse:before:w-[calc(100%+2px)] inline-flex max-w-full shrink-0 cursor-pointer items-center gap-1 rounded-full border text-xs font-medium ${field === undefined ? "whitespace-nowrap" : ""} not-disabled:not-aria-disabled:hover:border-accent disabled:cursor-default aria-disabled:cursor-default ${BAR_FACE[size]} ${selected ? `${CHOSEN_EDGE} ${SELECTED[tone]}` : resting}`}
      data-design-focus=""
      onClick={held ? undefined : onClick}
      onKeyDown={pressOnce(onKeyDown)}
      type="button"
    >
      {field === undefined ? null : <span className="shrink-0 font-normal">{field}</span>}
      <span
        className={field === undefined ? "relative truncate" : "relative min-w-0 wrap-anywhere"}
        title={title}
      >
        {label}
      </span>
      {removable ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
