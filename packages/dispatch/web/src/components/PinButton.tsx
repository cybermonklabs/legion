import type { ReactNode } from "react";

import {
  pageInkFill,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedHoverToSecondary,
} from "../theme/shell-classes";
import { dsHeight } from "./design-controls";
import { heldPress } from "./held-press";
import { useTooltips } from "./tooltips";

function PinIcon({ pinned }: { pinned: boolean }): ReactNode {
  return (
    <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
      <path
        d="M5 2.5h6v3l1.5 2v1H9v4.75L8 14.5l-1-1.25V8.5H3.5v-1L5 5.5z"
        fill={pinned ? "currentColor" : "none"}
        stroke="currentColor"
        strokeLinejoin="round"
        strokeWidth="1.25"
      />
    </svg>
  );
}

export function PinButton({
  busy,
  className,
  design = false,
  issueAction = false,
  label,
  onClick,
  pinned,
  quiet = false,
  title,
}: {
  busy?: string;
  className?: string;
  design?: boolean;
  issueAction?: boolean;
  label: string;
  onClick: () => void;
  pinned: boolean;
  quiet?: boolean;
  title?: string;
}): ReactNode {
  const tooltips = useTooltips();
  const resting =
    quiet || design
      ? textMutedHoverToSecondary
      : `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;
  const look = tooltips
    ? pinned
      ? `${primaryButtonBg} ${primaryButtonEnabledHoverBg}`
      : resting
    : pinned
      ? pageInkFill
      : quiet
        ? `${pageQuietText} hover:text-page-muted`
        : `${pageLineBorder} ${pageMutedText}`;
  const shape = design
    ? `ds-control inline-flex ${dsHeight} w-7 shrink-0 items-center justify-center rounded-md pointer-coarse:w-9`
    : `flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg ${quiet ? "" : "md:min-h-8 md:min-w-8"}`;
  return (
    <button
      aria-description={busy}
      aria-label={label}
      aria-pressed={pinned}
      className={`${shape} refused:cursor-not-allowed refused:opacity-50 ${look} ${className ?? ""}`}
      data-issue-action={issueAction ? "pin" : undefined}
      {...heldPress(busy !== undefined, onClick)}
      title={tooltips ? (busy ?? title ?? label) : undefined}
      type="button"
    >
      <PinIcon pinned={pinned} />
    </button>
  );
}
