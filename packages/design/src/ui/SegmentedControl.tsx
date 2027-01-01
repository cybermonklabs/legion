import type { ComponentPropsWithRef } from "react";
import { BAR_FACE, type BarSize, CHOSEN_EDGE } from "./control-size";
import { pressOnce } from "./press-once";

export interface Segment<Value extends string = string> {
  readonly count?: number;
  readonly label: string;
  readonly short?: string;
  readonly title?: string;
  readonly value: Value;
}

const TARGET =
  "any-pointer-coarse:relative any-pointer-coarse:min-w-11 any-pointer-coarse:before:absolute any-pointer-coarse:before:inset-x-0 any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:h-full any-pointer-coarse:before:min-h-[min(44px,2.75rem)] any-pointer-coarse:before:-translate-y-1/2";

const CHOSEN = `${CHOSEN_EDGE} font-semibold shadow-sm bg-surface text-text`;
const UNCHOSEN = "font-medium bg-transparent text-text-muted hover:text-text";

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
  readonly size?: BarSize;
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
  return (
    <fieldset
      {...props}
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
            aria-label={name}
            aria-pressed={chosen}
            className={`${TARGET} inline-flex shrink-0 cursor-pointer focus-visible:z-1 items-center gap-2 rounded-lg text-sm whitespace-nowrap ${BAR_FACE[size]} ${chosen ? CHOSEN : UNCHOSEN}`}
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
                    <span className="rounded-full bg-surface-muted-strong px-1 text-xs font-semibold tabular-nums">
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
