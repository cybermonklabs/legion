import { type ComponentPropsWithRef, cloneElement, type ReactElement, type ReactNode } from "react";
import {
  APP_FLOOR_OFF,
  BAR_FACE,
  type BarSize,
  CHOSEN_EDGE,
  CONTROL_FACE,
  CONTROL_TARGET,
} from "./control-size";
import { Icon } from "./Icon";
import type { SignName } from "./kind-signs";
import type { MarkedValue } from "./marked-value";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { Sign } from "./Sign";
import { useTooltipsOn } from "./TooltipsOff";

export type ChipTone = "danger" | "muted" | "neutral";
export type StatedTone = ChipTone | "refused" | "success" | "waiting";
type TextTone = StatedTone | "current" | "draft" | "info" | "label" | "status";
export type ChoiceTone = "danger" | "neutral" | "question";

interface Look {
  readonly colours: string;
  readonly edge?: string;
  readonly weight?: "font-semibold";
}

const QUIET = "bg-surface-hover text-ink-muted-strong";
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
const STATED: Readonly<Record<StatedTone, Look>> = {
  danger: { colours: "bg-surface-hover text-danger", edge: "border-border" },
  muted: { colours: QUIET, edge: "border-border" },
  neutral: { colours: "bg-surface-muted-strong text-text-muted" },
  refused: { colours: "bg-transparent text-danger", edge: "border-danger" },
  success: { colours: "bg-transparent text-success", edge: "border-success" },
  waiting: { colours: "bg-attention-tint text-attention-text", edge: "border-warning-line" },
};
const TEXT_LOOKS: Readonly<Record<TextTone, Look>> = {
  ...STATED,
  current: { colours: "bg-transparent text-text", edge: "border-text", weight: "font-semibold" },
  draft: {
    colours: "bg-transparent text-text-muted",
    edge: "border-dashed border-border-strong",
  },
  info: { colours: "bg-badge-info text-badge-info-ink", edge: "border-callout-info-line" },
  label: { colours: QUIET },
  status: { colours: "bg-surface-hover text-status-pill-ink", weight: "font-semibold" },
};

function coloursOf({ colours, edge = "border-transparent" }: Look): string {
  return `${edge} ${colours}`;
}

const BOX = "inline-flex max-w-full items-center justify-center gap-1";
const SHAPE = `${BOX} rounded-full border`;
const ONE_LINE = "shrink-0 whitespace-nowrap";
const WRAPPED_WORDS = "text-left wrap-anywhere";
const WRAPPING = `min-w-0 ${WRAPPED_WORDS}`;
const WRAPPED = `min-h-9 py-1 md:min-h-7 ${WRAPPING}`;
const CHOICE_WRAPPED = `min-h-9! min-w-0! py-0.5 ${WRAPPED_WORDS} md:min-h-7!`;
const IN_LINE = `${BOX} rounded-xl`;
const IN_A_LINK =
  "[@media(hover:hover)]:in-[a[href]:hover]:underline in-[a:focus-visible]:underline";
const LINK_ROOM = { box: "min-h-11 md:min-h-8", target: CONTROL_TARGET } as const;
const CHOICE_WORDS = "px-3 text-sm";
const SMALL_ON_PHONE = "px-2 text-xs md:px-3 md:text-sm";
const STATED_WORDS = "px-2 text-xs font-medium";

function pageFace(wrap: boolean): string {
  return wrap ? WRAPPED : `${ONE_LINE} ${CONTROL_FACE}`;
}

function lineBox(tone: TextTone): string {
  return TEXT_LOOKS[tone].edge === undefined ? IN_LINE : `${IN_LINE} border`;
}

type ChipLook =
  | {
      readonly removable?: boolean;
      readonly selected?: boolean;
      readonly sign?: never;
      readonly size?: BarSize;
      readonly smallOnPhone?: never;
      readonly tone?: ChipTone;
      readonly value?: never;
      readonly wrap?: never;
    }
  | {
      readonly removable?: never;
      readonly selected: boolean;
      readonly sign?: SignName | undefined;
      readonly size: "page";
      readonly smallOnPhone?: boolean;
      readonly tone?: ChoiceTone | undefined;
      readonly value?: MarkedValue | undefined;
      readonly wrap?: boolean;
    }
  | ({
      readonly selected?: never;
      readonly sign?: never;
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
    return `${ONE_LINE} ${BAR_FACE[size]} text-xs font-medium ${edge} ${selected ? SELECTED[tone] : coloursOf(STATED.muted)}`;
  }
  if (look.selected === undefined) {
    const { tone = "neutral", wrap = false } = look;
    return `${pageFace(wrap)} ${STATED_WORDS} ${coloursOf(STATED[tone])}`;
  }
  const { selected, smallOnPhone = false, tone = "neutral", wrap = false } = look;
  const words = smallOnPhone ? SMALL_ON_PHONE : CHOICE_WORDS;
  const colours = PAGE_CHOICE[tone][selected ? "chosen" : "resting"];
  const face = wrap ? CHOICE_WRAPPED : `${pageFace(false)} ${APP_FLOOR_OFF}`;
  return `${face} ${words} font-semibold ${edge} ${colours}`;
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
  readonly marks?: Readonly<Record<`data-${string}`, string>> | undefined;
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

interface TextFaceProps {
  readonly children?: ReactNode;
  readonly label?: string | undefined;
  readonly linked?: boolean;
  readonly marks?: ChipTextProps["marks"] | undefined;
  readonly size?: ChipTextProps["size"] | undefined;
  readonly tight?: boolean | undefined;
  readonly title?: string | undefined;
  readonly tone?: TextTone | undefined;
  readonly value?: MarkedValue | undefined;
  readonly wrap?: boolean | undefined;
}

function TextFace({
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
}: TextFaceProps) {
  const palette = usePaletteMark();
  const tooltips = useTooltipsOn();
  const face =
    size === "line"
      ? `${lineBox(tone)} ${tight ? "" : "px-2"} ${wrap ? `py-1 ${WRAPPING}` : `min-h-6 min-w-0 ${ONE_LINE}`}`
      : `${SHAPE} px-2 ${pageFace(wrap)}`;
  const { weight = "font-medium" } = TEXT_LOOKS[tone];
  return (
    <span
      data-chip=""
      {...marks}
      {...palette}
      className={`${face} text-xs ${weight} ${coloursOf(TEXT_LOOKS[tone])} ${linked ? IN_A_LINK : ""}`}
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

export function ChipText(props: ChipTextProps) {
  return <TextFace {...props} />;
}

export type ChipLinkProps = Omit<
  ComponentPropsWithRef<"a">,
  "children" | "className" | "style" | "title"
> &
  ChipTextProps & {
    readonly render?: ReactElement<ComponentPropsWithRef<"a">>;
    readonly room?: keyof typeof LINK_ROOM;
  };

export function ChipLink({
  children,
  label,
  marks,
  render,
  room,
  size,
  tight,
  title,
  tone,
  value,
  wrap,
  ...props
}: ChipLinkProps) {
  const tooltips = useTooltipsOn();
  const look = {
    ...props,
    ...usePaletteMark(),
    className: `inline-flex max-w-full items-center rounded-full ${room === undefined ? "" : LINK_ROOM[room]}`,
    "data-design-focus": "",
    title: tooltips ? title : undefined,
  };
  const face = (
    <TextFace
      label={label}
      linked
      marks={marks}
      size={size}
      tight={tight}
      tone={tone}
      value={value}
      wrap={wrap}
    >
      {children}
    </TextFace>
  );
  return render === undefined ? <a {...look}>{face}</a> : cloneElement(render, look, face);
}

export type ChipSizeProps = { readonly label: string } & (
  | { readonly size?: "page"; readonly tone?: never }
  | { readonly size: "line"; readonly tone: TextTone }
);

export function ChipSize({ label, size = "page", tone = "label" }: ChipSizeProps) {
  const box =
    size === "line" ? `${lineBox(tone)} min-h-6` : `${SHAPE} ${CONTROL_FACE} border-transparent`;
  return (
    <span
      aria-hidden="true"
      className={`invisible ${box} ${ONE_LINE} ${STATED_WORDS} before:content-[attr(data-chip-size)]`}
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
    sign,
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
      data-chip=""
      data-design-focus=""
      onClick={held ? undefined : onClick}
      onKeyDown={pressOnce(onKeyDown)}
      title={tooltips ? press : undefined}
      type="button"
    >
      {sign === undefined ? null : <Sign className="size-4 shrink-0" sign={sign} />}
      <Words label={label} title={tooltips ? title : undefined} value={value} wrap={wrap} />
      {press !== undefined ? <Icon name="close" /> : null}
      {removable === true ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
