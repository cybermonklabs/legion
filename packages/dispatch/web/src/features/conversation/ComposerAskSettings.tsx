import { Button, Checkbox } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { AskUrgency } from "../../api/types";
import { Chip } from "../../components/Chip";
import { heldField } from "../../components/held-press";
import { ASK_URGENCIES_ASCENDING, URGENCY_LABELS } from "../../components/list/urgency-words";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { textSecondaryOnSurface } from "../../theme/shell-classes";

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
        <legend className={`text-sm font-medium ${textSecondaryOnSurface}`}>Urgency</legend>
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
      <div className="flex">
        <Checkbox
          aria-disabled={sending || undefined}
          checked={multiple}
          label="Allow multiple"
          onCheckedChange={onMultipleChange}
          onKeyDown={(event) => submitOnModifiedEnter(event)}
          onKeyDownCapture={heldField(sending).onKeyDownCapture}
          weight="medium"
        />
      </div>
      <section aria-label="Options" className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-x-3">
          <p className={`text-sm font-medium ${textSecondaryOnSurface}`}>Options</p>
          <div className="flex items-center any-pointer-coarse:min-h-11">
            <Button onClick={onAddOption} variant="link" wrap>
              Add option
            </Button>
          </div>
        </div>
        {children}
      </section>
    </fieldset>
  );
}
