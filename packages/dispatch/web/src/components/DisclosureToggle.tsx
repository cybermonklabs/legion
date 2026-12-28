import { Button, Icon } from "@legion/design/ui/compact";
import type { ReactNode } from "react";

import { textSecondaryOnCanvas } from "../theme/shell-classes";

export function ChevronIcon({ expanded }: { expanded: boolean }): ReactNode {
  return (
    <span aria-hidden="true" className={`inline-flex shrink-0 transition-transform ${expanded ? "rotate-180" : ""}`}>
      <Icon name="chevron-down" />
    </span>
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
    <span className={`contents ${textClassName} [&>button]:text-inherit`}>
      <Button
        aria-controls={controls}
        aria-expanded={expanded}
        data-testid={testId}
        icon={expanded ? "chevron-down" : "chevron-right"}
        onClick={onToggle}
        variant="ghost"
      >
        {label}
      </Button>
    </span>
  );
}
