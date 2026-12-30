import type { ReactNode } from "react";

import { disclosureButtonText, textSecondaryOnCanvas } from "../theme/shell-classes";

export function ChevronIcon({ expanded }: { expanded: boolean }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className={`h-4 w-4 shrink-0 transition-transform ${expanded ? "rotate-180" : ""}`}
      fill="none"
      viewBox="0 0 16 16"
    >
      <path
        d="M4 6l4 4 4-4"
        stroke="currentColor"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.5"
      />
    </svg>
  );
}

export function DisclosureToggle({
  children,
  compact = false,
  controls,
  expanded,
  label,
  onToggle,
  testId,
  textClassName = textSecondaryOnCanvas,
}: {
  compact?: boolean;
  controls?: string;
  expanded: boolean;
  onToggle: () => void;
  testId?: string;
  textClassName?: string;
} & (
  | { children?: undefined; label: string }
  | { children: ReactNode; label?: undefined }
)): ReactNode {
  return (
    <button
      aria-controls={controls}
      aria-expanded={expanded}
      className={
        children !== undefined
          ? `flex min-h-8 w-full items-center gap-2 text-left text-xs ${textClassName}`
          : compact
            ? `bar-control flex max-w-full items-center gap-1 text-left ${textClassName}`
            : `flex min-h-11 items-center gap-1 text-sm font-medium ${textClassName}`
      }
      data-list-group-toggle={compact ? "" : undefined}
      data-testid={testId}
      onClick={onToggle}
      type="button"
    >
      {children ?? (compact ? <span className="truncate">{label}</span> : label)}
      <span
        className={`${children === undefined ? "" : "ml-auto shrink-0 "}${disclosureButtonText}`}
      >
        <ChevronIcon expanded={expanded} />
      </span>
    </button>
  );
}
