import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { AskUrgency } from "../../api/types";
import { Chip } from "../../components/Chip";
import { refusedFor } from "../../components/held-press";
import { ASK_URGENCIES_ASCENDING, URGENCY_LABELS } from "../../components/list/urgency-words";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { ComposerAllowMultiple } from "./ComposerAllowMultiple";

export function ComposerAskSettings({
  addOptionId,
  children,
  multiple,
  onAddOption,
  onMultipleChange,
  onUrgencyChange,
  refusal,
  sending,
  urgency,
}: {
  readonly addOptionId: string;
  readonly children: ReactNode;
  readonly multiple: boolean;
  readonly onAddOption: () => void;
  readonly onMultipleChange: (multiple: boolean) => void;
  readonly onUrgencyChange: (urgency: AskUrgency) => void;
  readonly refusal: string | undefined;
  readonly sending: boolean;
  readonly urgency: AskUrgency;
}): ReactNode {
  return (
    <div className="min-w-0 space-y-3">
      <fieldset disabled={refusal !== undefined}>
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
      <ComposerAllowMultiple
        multiple={multiple}
        onMultipleChange={onMultipleChange}
        refusal={refusal}
        sending={sending}
      />
      <section aria-label="Options" className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-x-3">
          <p className={`text-sm font-medium ${textSecondaryOnSurface}`}>Options</p>
          <div className="flex items-center any-pointer-coarse:min-h-11">
            <Button
              id={addOptionId}
              onClick={onAddOption}
              variant="link"
              wrap
              {...refusedFor(refusal)}
            >
              Add option
            </Button>
          </div>
        </div>
        {children}
      </section>
    </div>
  );
}
