import type { ComponentPropsWithRef } from "react";
import { BAR_FACE, type BarSize, CHOSEN_EDGE, CONTROL_TARGET } from "./control-size";
import { heldEnter } from "./held-enter";

export type ChipTone = "danger" | "muted" | "neutral";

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
  readonly label: string;
  readonly removable?: boolean;
  readonly selected?: boolean;
  readonly size?: BarSize;
  readonly tone?: ChipTone;
};

export function Chip({
  "aria-disabled": held,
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
  return (
    <button
      {...props}
      aria-disabled={held}
      aria-pressed={selected}
      className={`${CONTROL_TARGET} any-pointer-coarse:before:w-[calc(100%+2px)] inline-flex max-w-full shrink-0 cursor-pointer items-center gap-1 rounded-full border text-xs font-medium whitespace-nowrap not-disabled:not-aria-disabled:hover:border-accent disabled:cursor-default aria-disabled:cursor-default ${BAR_FACE[size]} ${selected ? `${CHOSEN_EDGE} ${SELECTED[tone]}` : RESTING}`}
      data-design-focus=""
      onClick={held ? undefined : onClick}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (heldEnter(event)) event.preventDefault();
      }}
      type="button"
    >
      <span className="truncate" title={title}>
        {label}
      </span>
      {removable ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
