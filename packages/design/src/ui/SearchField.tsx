import type { ComponentPropsWithRef } from "react";
import { APP_FLOOR_OFF, BAR_FACE, type BarSize } from "./control-size";
import { Kbd } from "./Kbd";
import { usePaletteMark } from "./PaletteScope";

export type SearchFieldPlace =
  | { readonly hint?: never; readonly inRow?: false }
  | { readonly hint?: string | undefined; readonly inRow: true };

export type SearchFieldProps = Omit<
  ComponentPropsWithRef<"input">,
  | "aria-disabled"
  | "aria-keyshortcuts"
  | "aria-label"
  | "aria-labelledby"
  | "children"
  | "className"
  | "disabled"
  | "size"
  | "style"
  | "type"
> & {
  readonly "aria-disabled"?: never;
  readonly "aria-labelledby"?: never;
  readonly beside?: boolean;
  readonly label: string;
  readonly size?: BarSize;
} & SearchFieldPlace;

export const SEARCH_HINT_ROOM = "pr-8";

export const SEARCH_ROW_SIDES: Readonly<Record<BarSize, string>> = {
  comfortable: "px-3",
  compact: "px-2",
  toolbar: "px-2",
};

const ROW_FRAME =
  "relative block h-7 min-w-0 self-center rounded-lg border border-border-strong bg-surface-recessed focus-within:border-focus has-focus-visible:ring-2 has-focus-visible:ring-focus pointer-coarse:h-9 any-pointer-coarse:min-w-11";

const ROW_INPUT = `absolute -inset-x-px top-1/2 block h-7 w-[calc(100%+2px)] -translate-y-1/2 border border-transparent bg-transparent text-sm text-ellipsis outline-none data-palette:text-text data-palette:placeholder:text-empty-state pointer-coarse:h-9 any-pointer-fine:text-sm! any-pointer-coarse:h-11 ${APP_FLOOR_OFF}`;

export function SearchField({
  label,
  beside = false,
  hidden,
  hint,
  inRow = false,
  size = "comfortable",
  ...props
}: SearchFieldProps) {
  const palette = usePaletteMark();
  const width = beside ? "flex-1" : "w-full";
  if (inRow) {
    return (
      <span {...palette} className={`${ROW_FRAME} ${width}`} data-search-frame="" hidden={hidden}>
        <input
          {...props}
          {...palette}
          aria-keyshortcuts={hint}
          aria-label={label}
          className={`${ROW_INPUT} ${SEARCH_ROW_SIDES[size]} ${hint === undefined ? "" : SEARCH_HINT_ROOM}`}
          type="search"
        />
        {hint === undefined ? null : (
          <span
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 right-2 flex -translate-y-1/2"
          >
            <Kbd>{hint}</Kbd>
          </span>
        )}
      </span>
    );
  }
  return (
    <input
      {...props}
      {...palette}
      aria-label={label}
      className={`block min-w-0 rounded-lg border border-border-strong bg-surface-recessed text-sm text-ellipsis focus:border-focus data-palette:text-text data-palette:placeholder:text-empty-state data-palette:focus:border-accent ${BAR_FACE[size]} ${width}`}
      data-design-focus=""
      hidden={hidden}
      type="search"
    />
  );
}
