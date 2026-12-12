import { Button, Checkbox } from "@legion/design";
import { Chip } from "@legion/design/components/Chip";
import type { ReactNode } from "react";
import type { AskUrgency } from "../../api/types";
import { ASK_URGENCIES_ASCENDING, URGENCY_LABELS } from "../inbox/ask-urgency";

/** The settings wait with the read-only question while an offered draft could replace them. */
export function ComposerAskSettings({
  children,
  disabled,
  multiple,
  onAddOption,
  onMultipleChange,
  onUrgencyChange,
  sending,
  urgency,
}: {
  readonly children: ReactNode;
  readonly disabled: boolean;
  readonly multiple: boolean;
  readonly onAddOption: () => void;
  readonly onMultipleChange: (multiple: boolean) => void;
  readonly onUrgencyChange: (urgency: AskUrgency) => void;
  readonly sending: boolean;
  readonly urgency: AskUrgency;
}): ReactNode {
  return (
    <fieldset className="min-w-0 space-y-3 border-0 p-0" disabled={disabled}>
      <fieldset>
        <legend className="type-meta text-text-muted">Urgency</legend>
        <div className="mt-1 flex flex-wrap gap-1">
          {ASK_URGENCIES_ASCENDING.map((value) => (
            <Chip
              key={value}
              onClick={() => onUrgencyChange(value)}
              selected={urgency === value}
              tone={value}
            >
              {URGENCY_LABELS[value]}
            </Chip>
          ))}
        </div>
      </fieldset>
      <Checkbox
        aria-disabled={sending || undefined}
        checked={multiple}
        disabled={disabled}
        label="Allow multiple"
        onCheckedChange={onMultipleChange}
      />
      <section aria-label="Options" className="space-y-2">
        <div className="flex items-center justify-between gap-3">
          <p className="type-meta text-text-muted">Options</p>
          <Button onClick={onAddOption} variant="ghost">
            Add option
          </Button>
        </div>
        {children}
      </section>
    </fieldset>
  );
}
