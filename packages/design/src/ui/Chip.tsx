import type { ComponentPropsWithRef, ReactNode } from "react";
import { BAR_FACE, type BarSize, CHOSEN_EDGE, CONTROL_FACE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

export type ChipTone = "danger" | "muted" | "neutral";
export type StatedTone = ChipTone | "refused" | "success" | "waiting";

const RESTING = "border-border bg-surface-hover text-ink-muted-strong";

const SELECTED: Readonly<Partial<Record<StatedTone, string>>> = {
  danger: "border-transparent bg-badge-danger-raised text-badge-danger-ink",
  muted: "border-transparent bg-surface-hover text-text-muted",
  neutral: "border-border-strong bg-surface-muted-strong text-text-muted",
} satisfies Record<ChipTone, string>;

const PAGE_RESTING = "border-border-strong bg-surface text-text-muted";
const PAGE_SELECTED = "border-primary bg-primary text-on-primary";
const PAGE_STATED: Readonly<Record<StatedTone, string>> = {
  danger: "border-border bg-surface-hover text-danger",
  muted: RESTING,
  neutral: "border-transparent bg-surface-muted-strong text-text-muted",
  refused: "border-danger bg-transparent text-danger",
  success: "border-success bg-transparent text-success",
  waiting: "border-warning-line bg-attention-tint text-attention-text",
};

const ONE_LINE = "shrink-0 whitespace-nowrap";
const WRAPPED = "min-h-9 min-w-0 py-1 text-left wrap-anywhere md:min-h-7";

interface Look {
  readonly selected: boolean | undefined;
  readonly size: BarSize | "page";
  readonly tone: StatedTone;
  readonly wrap: boolean;
}

function lookOf({ selected, size, tone, wrap }: Look): string {
  const edge = selected ? CHOSEN_EDGE : "";
  if (size !== "page") {
    return `${ONE_LINE} ${BAR_FACE[size]} text-xs font-medium ${edge} ${selected ? SELECTED[tone] : RESTING}`;
  }
  const face = wrap ? WRAPPED : `${ONE_LINE} ${CONTROL_FACE}`;
  if (selected === undefined) return `${face} px-2 text-xs font-medium ${PAGE_STATED[tone]}`;
  return `${face} px-3 text-sm font-semibold ${edge} ${selected ? PAGE_SELECTED : PAGE_RESTING}`;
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
  readonly removable?: boolean | { readonly title: string };
} & (
    | {
        readonly selected?: boolean;
        readonly size?: BarSize;
        readonly tone?: ChipTone;
        readonly value?: never;
        readonly wrap?: never;
      }
    | {
        readonly selected: boolean;
        readonly size: "page";
        readonly tone?: never;
        readonly value?: ReactNode;
        readonly wrap?: never;
      }
    | {
        readonly selected?: never;
        readonly size: "page";
        readonly tone?: StatedTone;
        readonly value?: ReactNode;
        readonly wrap?: boolean;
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
  wrap = false,
  ...props
}: ChipProps) {
  const palette = usePaletteMark();
  const tooltips = useTooltipsOn();
  const hover = tooltips ? title : undefined;
  const press = typeof removable === "object" ? removable.title : undefined;
  const stated =
    value === undefined ? null : (
      <>
        {" "}
        <span className="min-w-0 text-xs font-medium tabular-nums">{value}</span>
      </>
    );
  return (
    <button
      {...props}
      {...palette}
      aria-description={press ?? props["aria-description"]}
      aria-disabled={held}
      aria-pressed={selected}
      className={`${CONTROL_TARGET} any-pointer-coarse:before:h-[calc(100%+2px)] any-pointer-coarse:before:w-[calc(100%+2px)] inline-flex max-w-full cursor-pointer items-center gap-1 rounded-full border not-disabled:not-aria-disabled:hover:border-accent disabled:cursor-default aria-disabled:cursor-default ${lookOf({ selected, size, tone, wrap })}`}
      data-design-focus=""
      onClick={held ? undefined : onClick}
      onKeyDown={pressOnce(onKeyDown)}
      title={tooltips ? press : undefined}
      type="button"
    >
      {wrap ? (
        <>
          <span className={value === undefined ? "min-w-0" : "shrink-0 font-normal"} title={hover}>
            {label}
          </span>
          {stated}
        </>
      ) : (
        <span className="relative truncate" title={hover}>
          {label}
          {stated}
        </span>
      )}
      {press !== undefined ? <Icon name="close" /> : null}
      {removable === true ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
