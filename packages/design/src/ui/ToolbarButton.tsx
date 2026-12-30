import type { ComponentPropsWithRef } from "react";
import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";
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
  comfortable: `${CONTROL_FACE} px-3`,
  compact: `${CONTROL_FACE} px-2`,
  toolbar: `${CONTROL_FACE} px-2`,
};

const GLYPH_ONLY: Readonly<Record<ToolbarButtonSize, string>> = {
  comfortable: `${CONTROL_FACE} min-w-9 px-2 md:min-w-7`,
  compact: `${CONTROL_FACE} min-w-9 px-1 md:min-w-7`,
  toolbar: `${CONTROL_FACE} min-w-9 px-1 md:min-w-7`,
};

const CORNERS = { left: "rounded-l-md", none: "rounded-md", right: "rounded-r-md" } as const;

const APP_HEIGHT_FLOOR_OFF = "min-h-0!";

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
  onKeyDown,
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
      className={`${CONTROL_TARGET} ${APP_HEIGHT_FLOOR_OFF} inline-flex shrink-0 cursor-pointer items-center justify-center gap-2 text-sm whitespace-nowrap aria-disabled:cursor-not-allowed ${CORNERS[joined ?? "none"]} ${TONE[tone]} ${alone ? GLYPH_ONLY[size] : WORDS[size]} ${alone && joined !== undefined ? "any-pointer-coarse:min-w-11" : ""}`}
      data-design-focus=""
      onKeyDown={(event) => {
        if (event.repeat && event.key === "Enter") event.preventDefault();
        onKeyDown?.(event);
      }}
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
