import type { ComponentPropsWithRef } from "react";
import { CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

export type ToolbarGlyphCount = number | "unknown";

export type ToolbarGlyphValue =
  | IconName
  | { readonly text: string }
  | { readonly words: string; readonly count: ToolbarGlyphCount };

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
      {glyph.count === "unknown" ? glyph.words : `${glyph.words} ${glyph.count}`}
    </span>
  );
}

export type ToolbarButtonSize = "comfortable" | "compact" | "toolbar";
export type ToolbarButtonTone = "filled" | "pressed" | "quiet" | "tint";

const TONE: Readonly<Record<ToolbarButtonTone, string>> = {
  filled:
    "font-semibold bg-primary text-on-primary not-aria-disabled:hover:bg-primary-hover aria-disabled:bg-border-strong aria-disabled:text-text-muted",
  pressed: "font-medium bg-surface-hover text-text-muted",
  quiet:
    "font-medium bg-transparent text-text-muted hover:bg-surface-hover aria-disabled:text-text-disabled",
  tint: "font-medium bg-badge-info-raised text-filter-active-ink",
};

const WORDS: Readonly<Record<ToolbarButtonSize, string>> = {
  comfortable: "min-h-11 px-3 py-2",
  compact: "min-h-11 px-2 py-1 md:min-h-8",
  toolbar: "min-h-11 px-2 py-1 xl:h-8.5 xl:min-h-0",
};

const GLYPH_ONLY: Readonly<Record<ToolbarButtonSize, string>> = {
  comfortable: "min-h-11 min-w-11 p-2",
  compact: "min-h-11 min-w-11 p-1 md:min-h-8 md:min-w-8",
  toolbar: "min-h-11 min-w-11 p-1 xl:h-8.5 xl:min-h-0 xl:min-w-8.5",
};

const CORNERS = { left: "rounded-l-lg", none: "rounded-lg", right: "rounded-r-lg" } as const;

export type ToolbarButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly label: string;
  readonly glyph?: ToolbarGlyphValue;
  readonly glyphOnly?: boolean;
  readonly count?: number;
  readonly joined?: "left" | "right";
  readonly size?: ToolbarButtonSize;
  readonly tone?: ToolbarButtonTone;
};

export function ToolbarButton({
  label,
  glyph,
  glyphOnly = false,
  count = 0,
  joined,
  size = "comfortable",
  tone = "quiet",
  "aria-label": ariaLabel,
  title,
  ...props
}: ToolbarButtonProps) {
  const counted = count > 0 ? ` · ${count}` : "";
  const alone = glyphOnly && glyph !== undefined;
  const name = ariaLabel ?? (alone ? label + counted : undefined);
  return (
    <button
      {...props}
      aria-label={name}
      className={`${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer items-center justify-center gap-2 text-sm whitespace-nowrap aria-disabled:cursor-not-allowed ${CORNERS[joined ?? "none"]} ${TONE[tone]} ${alone ? GLYPH_ONLY[size] : WORDS[size]} ${alone && joined !== undefined ? "any-pointer-coarse:min-w-11" : ""}`}
      data-design-focus=""
      title={title ?? name}
      type="button"
    >
      {alone ? (
        <span className="relative inline-flex">
          <ToolbarGlyph glyph={glyph} />
          {count > 0 ? (
            <span
              aria-hidden="true"
              className="absolute -top-1.5 -right-2 min-w-4 rounded-full bg-primary px-1 text-center text-[10px] leading-4 font-semibold tabular-nums text-on-primary"
            >
              {count}
            </span>
          ) : null}
        </span>
      ) : (
        <>
          <ToolbarGlyph glyph={glyph} />
          {label}
          {counted}
        </>
      )}
    </button>
  );
}
