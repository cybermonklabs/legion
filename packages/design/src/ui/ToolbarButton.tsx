import type { ComponentPropsWithRef } from "react";
import { CountMark } from "./Count";
import {
  APP_HEIGHT_FLOOR_OFF,
  type BarSize,
  CHOSEN_EDGE,
  CONTROL_FACE,
  CONTROL_TARGET,
} from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

export type ToolbarGlyphValue =
  | IconName
  | { readonly text: string }
  | { readonly words: string; readonly count: number | undefined };

export function ToolbarGlyph({ glyph }: { readonly glyph: ToolbarGlyphValue | undefined }) {
  if (glyph === undefined) return null;
  if (typeof glyph === "string") return <Icon name={glyph} />;
  if (!("words" in glyph)) {
    return (
      <span aria-hidden="true" className="text-sm">
        {glyph.text}
      </span>
    );
  }
  return (
    <span aria-hidden="true" className="text-xs tabular-nums">
      {glyph.count === undefined ? glyph.words : `${glyph.words} ${glyph.count}`}
    </span>
  );
}

export type ToolbarButtonTone = "filled" | "pressed" | "quiet" | "tint";

const TONE: Readonly<Record<ToolbarButtonTone, string>> = {
  filled:
    "font-semibold bg-primary text-on-primary not-data-palette:not-aria-disabled:hover:bg-primary-hover aria-disabled:bg-border-strong aria-disabled:text-text-muted",
  pressed: `${CHOSEN_EDGE} font-medium bg-surface-hover text-text-muted`,
  quiet:
    "font-medium bg-transparent text-text-muted hover:bg-surface-hover aria-disabled:text-text-disabled",
  tint: "font-medium bg-badge-info-raised text-filter-active-ink",
};

const WORDS_PADDING: Readonly<Record<BarSize, string>> = {
  comfortable: "px-3",
  compact: "px-2",
  toolbar: "px-2",
};

const GLYPH_PADDING: Readonly<Record<BarSize, string>> = {
  comfortable: "px-2",
  compact: "px-1",
  toolbar: "px-1",
};

const CORNERS = { left: "rounded-l-md", none: "rounded-md", right: "rounded-r-md" } as const;

export type ToolbarButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly label: string;
  readonly glyph?: ToolbarGlyphValue;
  readonly glyphOnly?: boolean;
  readonly count?: number;
  readonly joined?: "left" | "right";
  readonly size?: BarSize;
  readonly tone?: ToolbarButtonTone;
  readonly trailingGlyph?: IconName;
  readonly type?: "button" | "submit";
};

export function ToolbarButton({
  label,
  glyph,
  glyphOnly = false,
  count = 0,
  joined,
  size = "comfortable",
  tone = "quiet",
  trailingGlyph,
  "aria-label": ariaLabel,
  onKeyDown,
  title,
  type = "button",
  ...props
}: ToolbarButtonProps) {
  const counted = count > 0 ? ` · ${count}` : "";
  const alone = glyphOnly && glyph !== undefined;
  const name = ariaLabel ?? (alone ? label + counted : undefined);
  const tooltips = useTooltipsOn();
  return (
    <button
      {...props}
      {...usePaletteMark()}
      aria-label={name}
      className={`${CONTROL_TARGET} ${CONTROL_FACE} ${APP_HEIGHT_FLOOR_OFF} inline-flex shrink-0 cursor-pointer items-center justify-center gap-2 text-sm whitespace-nowrap aria-disabled:cursor-not-allowed ${CORNERS[joined ?? "none"]} ${TONE[tone]} ${alone ? `min-w-9 md:min-w-7 ${GLYPH_PADDING[size]}` : WORDS_PADDING[size]} ${joined === undefined ? "" : "any-pointer-coarse:min-w-11"}`}
      data-design-focus=""
      onKeyDown={pressOnce(onKeyDown)}
      title={tooltips ? (title ?? name) : undefined}
      type={type}
    >
      {alone ? (
        <span className="relative inline-flex">
          <ToolbarGlyph glyph={glyph} />
          {count > 0 ? <CountMark value={count} /> : null}
        </span>
      ) : (
        <>
          <ToolbarGlyph glyph={glyph} />
          {label}
          {counted}
          {trailingGlyph === undefined ? null : <Icon name={trailingGlyph} />}
        </>
      )}
    </button>
  );
}
