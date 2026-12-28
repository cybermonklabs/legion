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
  controls,
  expanded,
  label,
  onToggle,
  testId,
  textClassName = textSecondaryOnCanvas,
}: {
  controls?: string;
  expanded: boolean;
  label: string;
  onToggle: () => void;
  testId?: string;
  textClassName?: string;
}): ReactNode {
  return (
    <button
      aria-controls={controls}
      aria-expanded={expanded}
      className={`flex min-h-11 items-center gap-1 text-sm font-medium ${textClassName}`}
      data-testid={testId}
      onClick={onToggle}
      type="button"
    >
      {label}
      <span className={disclosureButtonText}>
        <ChevronIcon expanded={expanded} />
      </span>
    </button>
  );
}
