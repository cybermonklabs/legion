import { ComposerPrimitive } from "@assistant-ui/react";
import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

interface CleanProps {
  children: ReactNode;
  expanded: boolean;
  label: string;
  measure: () => DOMRect;
}

export function Clean({ children, expanded, label, measure }: CleanProps) {
  return (
    <div
      className={expanded ? "p-2 rounded-lg bg-surface text-sm" : "p-4 rounded-md text-muted"}
      style={{ width: measure().width }}
    >
      <Button>{label}</Button>
      <ComposerPrimitive.Input render={<textarea aria-label="Composer" />} />
      <input type="hidden" />
      <input aria-label="Attach file" type={"file"} />
      {children}
    </div>
  );
}
