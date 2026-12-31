import type { ComponentPropsWithRef, ReactNode } from "react";
import { BAR_FACE, type BarSize, CHOSEN_EDGE, CONTROL_FACE, CONTROL_TARGET } from "./control-size";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

export type ChipTone = "danger" | "muted" | "neutral";

const RESTING = "border-border bg-surface-hover text-ink-muted-strong";

const SELECTED: Readonly<Record<ChipTone, string>> = {
  danger: "border-transparent bg-badge-danger-raised text-badge-danger-ink",
  muted: "border-transparent bg-surface-hover text-text-muted",
  neutral: "border-border-strong bg-surface-muted-strong text-text-muted",
};

const FACE: Readonly<Record<BarSize | "page", string>> = {
  ...BAR_FACE,
  page: `${CONTROL_FACE} px-3`,
};

const PAGE_RESTING = "border-border-strong bg-surface text-text-muted";
const PAGE_SELECTED = "border-primary bg-primary text-on-primary";

function lookOf(size: BarSize | "page", tone: ChipTone, selected = false): string {
  const edge = selected ? CHOSEN_EDGE : "";
  if (size === "page") {
    return `text-sm font-semibold ${edge} ${selected ? PAGE_SELECTED : PAGE_RESTING}`;
  }
  return `text-xs font-medium ${edge} ${selected ? SELECTED[tone] : RESTING}`;
}

export type ChipProps = Omit<
  ComponentPropsWithRef<"button">,
  | "aria-disabled"
  | "aria-pressed"
  | "children"
  | "className"
  | "disabled"
  | "style"
  | "type"
  | "value"
> & {
  readonly "aria-disabled"?: boolean;
  readonly label: string;
  readonly removable?: boolean;
} & (
    | {
        readonly selected?: boolean;
        readonly size?: BarSize;
        readonly tone?: ChipTone;
        readonly value?: never;
      }
    | {
        readonly selected: boolean;
        readonly size: "page";
        readonly tone?: never;
        readonly value?: ReactNode;
      }
  );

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
  value,
  ...props
}: ChipProps) {
  const palette = usePaletteMark();
  const tooltips = useTooltipsOn();
  return (
    <button
      {...props}
      {...palette}
      aria-disabled={held}
      aria-pressed={selected}
      className={`${CONTROL_TARGET} any-pointer-coarse:before:w-[calc(100%+2px)] inline-flex max-w-full shrink-0 cursor-pointer items-center gap-1 rounded-full border whitespace-nowrap not-disabled:not-aria-disabled:hover:border-accent disabled:cursor-default aria-disabled:cursor-default ${FACE[size]} ${lookOf(size, tone, selected)}`}
      data-design-focus=""
      onClick={held ? undefined : onClick}
      onKeyDown={pressOnce(onKeyDown)}
      type="button"
    >
      <span className="relative truncate" title={tooltips ? title : undefined}>
        {label}
        {value === undefined ? null : (
          <>
            {" "}
            <span className="text-xs font-medium tabular-nums">{value}</span>
          </>
        )}
      </span>
      {removable ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
