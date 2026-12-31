import type { ComponentPropsWithRef } from "react";
import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

export type StateTone = "neutral" | "draft" | "success" | "danger";

const TONE: Readonly<Record<StateTone, string>> = {
  neutral: "border-transparent bg-surface-hover text-text-muted",
  draft: "border-dashed border-border-strong bg-surface text-text-muted",
  success: "border-success bg-surface text-success",
  danger: "border-danger bg-surface text-danger",
};

const OPEN_CHOICE = "border-border-strong bg-surface text-text-muted";

const CHOSEN =
  "border-primary bg-primary text-on-primary forced-colors:border-3 forced-colors:border-[Highlight]";

const WRAPS = "min-h-9 py-1 text-left wrap-anywhere md:min-h-7";

export type StateChipProps = Omit<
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
  readonly value?: number | string;
  readonly wrap?: boolean;
} & (
    | { readonly chosen?: never; readonly tone?: StateTone }
    | { readonly chosen: boolean; readonly tone?: never }
  );

export function StateChip({
  "aria-disabled": held,
  chosen,
  label,
  onClick,
  onKeyDown,
  removable = false,
  title,
  tone = "neutral",
  value,
  wrap = false,
  ...props
}: StateChipProps) {
  const palette = usePaletteMark();
  const tooltips = useTooltipsOn();
  const words = value === undefined ? label : `${label} ${value}`;
  const whole = tooltips && !wrap && title === undefined ? words : undefined;
  const look = chosen === undefined ? TONE[tone] : chosen ? CHOSEN : OPEN_CHOICE;
  return (
    <button
      {...props}
      {...palette}
      aria-disabled={held}
      aria-pressed={chosen}
      className={`${CONTROL_TARGET} inline-flex max-w-full shrink-0 cursor-pointer items-center gap-1 rounded-full border px-3 text-xs font-medium not-aria-disabled:hover:border-accent aria-disabled:cursor-default aria-disabled:opacity-60 ${wrap ? WRAPS : `${CONTROL_FACE} whitespace-nowrap`} ${look}`}
      data-design-focus=""
      onClick={held ? undefined : onClick}
      onKeyDown={pressOnce(onKeyDown)}
      title={tooltips ? title : undefined}
      type="button"
    >
      <span className={wrap ? "min-w-0" : "truncate"} title={whole}>
        {value === undefined ? (
          label
        ) : (
          <>
            <span className="font-normal">{label}</span>{" "}
            <span className="tabular-nums">{value}</span>
          </>
        )}
      </span>
      {removable ? <Icon name="close" /> : null}
    </button>
  );
}
