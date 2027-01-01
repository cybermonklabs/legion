import type { ComponentPropsWithRef, ReactNode } from "react";
import {
  APP_FLOOR_OFF,
  BAR_FACE,
  type BarSize,
  CHOSEN_EDGE,
  CONTROL_FACE,
  CONTROL_TARGET,
} from "./control-size";
import { Icon } from "./Icon";
import type { MarkedValue } from "./marked-value";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

export type ChipTone = "danger" | "muted" | "neutral";
export type StatedTone = ChipTone | "refused" | "success" | "waiting";
type TextTone = StatedTone | "current" | "draft" | "info" | "status";
export type ChoiceTone = "danger" | "neutral" | "question";

const RESTING = "border-border bg-surface-hover text-ink-muted-strong";

const CHOSEN_DANGER = "border-transparent bg-badge-danger-raised text-badge-danger-ink";
const RESTING_CHOICE = "border-border-strong bg-surface text-text-muted";

const SELECTED: Readonly<Record<ChipTone, string>> = {
  danger: CHOSEN_DANGER,
  muted: "border-transparent bg-surface-hover text-text-muted",
  neutral: "border-border-strong bg-surface-muted-strong text-text-muted",
};

const PAGE_CHOICE: Readonly<Record<ChoiceTone, { chosen: string; resting: string }>> = {
  danger: { chosen: CHOSEN_DANGER, resting: RESTING_CHOICE },
  neutral: {
    chosen: "border-primary bg-primary text-on-primary",
    resting: RESTING_CHOICE,
  },
  question: {
    chosen: "border-page-question bg-page-question text-page-paper",
    resting: "border-page-question bg-surface text-page-question",
  },
};
const STATED: Readonly<Record<StatedTone, string>> = {
  danger: "border-border bg-surface-hover text-danger",
  muted: RESTING,
  neutral: "border-transparent bg-surface-muted-strong text-text-muted",
  refused: "border-danger bg-transparent text-danger",
  success: "border-success bg-transparent text-success",
  waiting: "border-warning-line bg-attention-tint text-attention-text",
};
const TEXT_TONES: Readonly<Record<TextTone, string>> = {
  ...STATED,
  current: "border-text bg-transparent text-text",
  draft: "border-dashed border-border-strong bg-transparent text-text-muted",
  info: "border-callout-info-line bg-badge-info text-badge-info-ink",
  muted: "border-transparent bg-surface-hover text-ink-muted-strong",
  status: "border-transparent bg-surface-hover text-status-pill-ink",
};

const BOX = "inline-flex max-w-full items-center justify-center gap-1";
const SHAPE = `${BOX} rounded-full border`;
const ONE_LINE = "shrink-0 whitespace-nowrap";
const WRAPPING = "min-w-0 text-left wrap-anywhere";
const WRAPPED = `min-h-9 py-1 md:min-h-7 ${WRAPPING}`;
const IN_LINE = `${BOX} rounded-xl`;
const WITHOUT_EDGE: ReadonlySet<TextTone> = new Set(["muted", "neutral", "status"]);
const BOLD: ReadonlySet<TextTone> = new Set(["current", "status"]);
const IN_A_LINK = "in-[a:hover]:underline";
const CHOICE_WORDS = "px-3 text-sm";
const SMALL_ON_PHONE = "px-2 text-xs md:px-3 md:text-sm";
const STATED_WORDS = "px-2 text-xs font-medium";

type ChipLook =
  | {
      readonly removable?: boolean;
      readonly selected?: boolean;
      readonly size?: BarSize;
      readonly smallOnPhone?: never;
      readonly tone?: ChipTone;
      readonly value?: never;
      readonly wrap?: never;
    }
  | {
      readonly removable?: never;
      readonly selected: boolean;
      readonly size: "page";
      readonly smallOnPhone?: boolean;
      readonly tone?: ChoiceTone | undefined;
      readonly value?: MarkedValue | undefined;
      readonly wrap?: never;
    }
  | ({
      readonly selected?: never;
      readonly size: "page";
      readonly smallOnPhone?: never;
      readonly tone?: StatedTone;
      readonly wrap?: boolean;
    } & (
      | { readonly removable?: never; readonly value?: MarkedValue | undefined }
      | { readonly removable: { readonly title: string }; readonly value?: never }
    ));

function lookOf(look: ChipLook): string {
  const edge = look.selected ? CHOSEN_EDGE : "";
  if (look.size !== "page") {
    const { selected, size = "comfortable", tone = "neutral" } = look;
    return `${ONE_LINE} ${BAR_FACE[size]} text-xs font-medium ${edge} ${selected ? SELECTED[tone] : RESTING}`;
  }
  if (look.selected === undefined) {
    const { tone = "neutral", wrap = false } = look;
    return `${wrap ? WRAPPED : `${ONE_LINE} ${CONTROL_FACE}`} ${STATED_WORDS} ${STATED[tone]}`;
  }
  const { selected, smallOnPhone = false, tone = "neutral" } = look;
  const words = smallOnPhone ? SMALL_ON_PHONE : CHOICE_WORDS;
  const colours = PAGE_CHOICE[tone][selected ? "chosen" : "resting"];
  return `${ONE_LINE} ${CONTROL_FACE} ${APP_FLOOR_OFF} ${words} font-semibold ${edge} ${colours}`;
}

interface WordsProps {
  readonly label: string;
  readonly title?: string | undefined;
  readonly value?: MarkedValue | undefined;
  readonly wrap: boolean;
}

function Words({ label, title, value, wrap }: WordsProps) {
  const lines = value === undefined ? "min-w-0" : "flex min-w-0 items-center gap-1";
  return (
    <span className={wrap ? lines : "truncate"} title={title}>
      {wrap && value !== undefined ? <span className="shrink-0 font-normal">{label}</span> : label}
      {value === undefined ? null : (
        <>
          {" "}
          <span {...value.marks} className="min-w-0 text-xs font-medium tabular-nums">
            {value.value}
          </span>
        </>
      )}
    </span>
  );
}

export type ChipTextProps = {
  readonly linked?: boolean;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly title?: string | undefined;
  readonly tone?: TextTone;
  readonly wrap?: boolean;
} & (
  | { readonly size?: "line"; readonly tight?: boolean }
  | { readonly size: "page"; readonly tight?: never }
) &
  (
    | {
        readonly children?: never;
        readonly label: string;
        readonly value?: MarkedValue | undefined;
      }
    | { readonly children: ReactNode; readonly label?: never; readonly value?: never }
  );

export function ChipText({
  children,
  label,
  linked = false,
  marks,
  size = "line",
  tight = false,
  title,
  tone = "neutral",
  value,
  wrap = false,
}: ChipTextProps) {
  const palette = usePaletteMark();
  const tooltips = useTooltipsOn();
  const edge = WITHOUT_EDGE.has(tone) ? "" : "border";
  const face =
    size === "line"
      ? `${IN_LINE} ${edge} ${tight ? "" : "px-2"} ${wrap ? `py-1 ${WRAPPING}` : `min-h-6 ${ONE_LINE}`}`
      : `${SHAPE} px-2 ${wrap ? WRAPPED : `${ONE_LINE} ${CONTROL_FACE}`}`;
  const weight = BOLD.has(tone) ? "font-semibold" : "font-medium";
  return (
    <span
      {...marks}
      {...palette}
      className={`${face} text-xs ${weight} ${TEXT_TONES[tone]} ${linked ? IN_A_LINK : ""}`}
      title={tooltips ? title : undefined}
    >
      {label === undefined ? (
        <span className={wrap ? "min-w-0" : "truncate"}>{children}</span>
      ) : (
        <Words label={label} value={value} wrap={wrap} />
      )}
    </span>
  );
}

const SIZES: Readonly<Record<"line" | "page", string>> = {
  line: `${IN_LINE} min-h-6`,
  page: `${SHAPE} ${CONTROL_FACE} border-transparent`,
};

export function ChipSize({
  label,
  size = "page",
}: {
  readonly label: string;
  readonly size?: "line" | "page";
}) {
  return (
    <span
      aria-hidden="true"
      className={`invisible ${SIZES[size]} ${ONE_LINE} ${STATED_WORDS} before:content-[attr(data-chip-size)]`}
      data-chip-size={label}
    />
  );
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
} & ChipLook;

export function Chip(chip: ChipProps) {
  const {
    "aria-disabled": held,
    label,
    onClick,
    onKeyDown,
    removable = false,
    selected,
    size,
    smallOnPhone,
    title,
    tone,
    value,
    wrap = false,
    ...props
  } = chip;
  const palette = usePaletteMark();
  const tooltips = useTooltipsOn();
  const press = typeof removable === "object" ? removable.title : undefined;
  return (
    <button
      {...props}
      {...palette}
      aria-description={press ?? props["aria-description"]}
      aria-disabled={held}
      aria-pressed={removable ? undefined : selected}
      className={`${CONTROL_TARGET} any-pointer-coarse:before:h-[calc(100%+2px)] any-pointer-coarse:before:w-[calc(100%+2px)] ${SHAPE} *:relative cursor-pointer not-disabled:not-aria-disabled:hover:border-accent disabled:cursor-default aria-disabled:cursor-default ${lookOf(chip)}`}
      data-design-focus=""
      onClick={held ? undefined : onClick}
      onKeyDown={pressOnce(onKeyDown)}
      title={tooltips ? press : undefined}
      type="button"
    >
      <Words label={label} title={tooltips ? title : undefined} value={value} wrap={wrap} />
      {press !== undefined ? <Icon name="close" /> : null}
      {removable === true ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
