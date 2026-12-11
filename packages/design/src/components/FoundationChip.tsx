import type { ReactNode } from "react";
import { heldPress } from "./held-press";
import { CHIP_CLASS, FOCUS_RING_CLASS } from "./recipes";

export type ChipTone =
  | "neutral"
  | "accent"
  | "attention"
  | "danger"
  | "success"
  | "progress"
  | "merged";
export interface FoundationChipProps {
  children: ReactNode;
  selected?: boolean;
  tone?: ChipTone;
  onPress?: () => void;
  onRemove?: () => void;
  removeLabel?: string;
  held?: boolean;
  className?: string;
}

const TONE_CLASS: Record<ChipTone, string> = {
  neutral: "text-text",
  accent: "text-accent",
  attention: "text-attention",
  danger: "text-danger",
  success: "text-success",
  progress: "text-progress",
  merged: "text-merged",
};

/** A label followed by an optional remove action; neither action nests inside the other. */
export function FoundationChip({
  children,
  selected,
  tone = "neutral",
  onPress,
  onRemove,
  removeLabel = "Remove",
  held = false,
  className,
}: FoundationChipProps) {
  const look = CHIP_CLASS.replace("text-text", TONE_CLASS[tone]).replace(
    "border-border",
    selected ? "border-accent" : "border-border"
  );
  return (
    <span
      className={[look, selected ? "font-medium" : undefined, className].filter(Boolean).join(" ")}
      data-selected={selected || undefined}
      data-tone={tone}
    >
      {onPress ? (
        <button
          type="button"
          {...heldPress(held, onPress)}
          aria-pressed={selected}
          className={`inline-flex min-w-0 items-center gap-1 rounded-full ${FOCUS_RING_CLASS}`}
        >
          {children}
        </button>
      ) : (
        children
      )}
      {onRemove && (
        <button
          type="button"
          {...heldPress(held, onRemove)}
          aria-label={removeLabel}
          className={`inline-flex shrink-0 items-center justify-center rounded-full ${FOCUS_RING_CLASS}`}
        >
          <svg
            aria-hidden="true"
            viewBox="0 0 16 16"
            className="size-4"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
          >
            <path d="m4 4 8 8M12 4l-8 8" />
          </svg>
        </button>
      )}
    </span>
  );
}

export { FoundationChip as Chip };
