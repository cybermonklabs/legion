import type { ComponentPropsWithRef } from "react";
import {
  APP_HEIGHT_FLOOR_OFF,
  BAR_FACE,
  type BarSize,
  CHOSEN_EDGE,
  CONTROL_FACE,
  JOINED_TARGET,
} from "./control-size";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";

export interface Segment<Value extends string = string> {
  readonly count?: number;
  readonly label: string;
  readonly short?: string;
  readonly title?: string;
  readonly value: Value;
}

const CHOSEN = `${CHOSEN_EDGE} font-semibold shadow-sm bg-surface text-text`;
const UNCHOSEN = "font-medium bg-transparent text-text-muted hover:text-text";
const PAGE_FACE = `${CONTROL_FACE} ${APP_HEIGHT_FLOOR_OFF}`;

export type SegmentedControlProps<Value extends string = string> = Omit<
  ComponentPropsWithRef<"fieldset">,
  | "aria-disabled"
  | "aria-label"
  | "aria-labelledby"
  | "children"
  | "className"
  | "disabled"
  | "onChange"
  | "style"
> & {
  readonly "aria-disabled"?: never;
  readonly "aria-labelledby"?: never;
  readonly label: string;
  readonly narrow?: boolean;
  readonly onChange: (value: NoInfer<Value>) => void;
  readonly parts: readonly [Segment<Value>, Segment<Value>, ...Segment<Value>[]];
  readonly size?: BarSize | "page";
  readonly value: NoInfer<Value>;
};

export function SegmentedControl<Value extends string>({
  label,
  narrow = false,
  onChange,
  onKeyDown,
  parts,
  size = "comfortable",
  value,
  ...props
}: SegmentedControlProps<Value>) {
  const palette = usePaletteMark();
  return (
    <fieldset
      {...props}
      {...palette}
      aria-label={label}
      className="isolate inline-flex shrink-0 items-stretch rounded-lg bg-surface-hover"
      onKeyDown={pressOnce(onKeyDown)}
    >
      {parts.map((part) => {
        const chosen = part.value === value;
        const counted = part.count !== undefined && part.count > 0;
        const short = narrow ? part.short : undefined;
        const name =
          part.title ??
          (short === undefined ? undefined : counted ? `${part.label} ${part.count}` : part.label);
        return (
          <button
            {...palette}
            aria-label={name}
            aria-pressed={chosen}
            className={`${JOINED_TARGET} inline-flex shrink-0 cursor-pointer focus-visible:z-1 items-center gap-2 rounded-lg text-sm whitespace-nowrap ${size === "page" ? `${PAGE_FACE} ${narrow ? "px-2" : "px-3"}` : BAR_FACE[size]} ${chosen ? CHOSEN : UNCHOSEN}`}
            data-design-focus=""
            key={part.value}
            onClick={() => onChange(part.value)}
            title={part.title}
            type="button"
          >
            {short === undefined ? (
              <>
                {part.label}
                {counted ? (
                  <>
                    {" "}
                    <span
                      {...palette}
                      className="rounded-full bg-surface-muted-strong px-1 text-xs font-semibold tabular-nums"
                    >
                      {part.count}
                    </span>
                  </>
                ) : null}
              </>
            ) : counted ? (
              `${short} · ${part.count}`
            ) : (
              short
            )}
          </button>
        );
      })}
    </fieldset>
  );
}
