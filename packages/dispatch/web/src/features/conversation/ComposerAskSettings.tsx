import { Button, Chip, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { AskUrgency } from "../../api/types";
import { CONTROL } from "../../components/control-names";
import { refusedFor } from "../../components/held-press";
import { ASK_URGENCIES_ASCENDING, URGENCY_LABELS } from "../../components/list/urgency-words";
import { useTooltips } from "../../components/tooltips";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { ComposerAllowMultiple } from "./ComposerAllowMultiple";

export function ComposerAskSettings({
  children,
  multiple,
  onAddOption,
  onMultipleChange,
  onUrgencyChange,
  refusal,
  sending,
  urgency,
}: {
  readonly children: ReactNode;
  readonly multiple: boolean;
  readonly onAddOption: () => void;
  readonly onMultipleChange: (multiple: boolean) => void;
  readonly onUrgencyChange: (urgency: AskUrgency) => void;
  readonly refusal: string | undefined;
  readonly sending: boolean;
  readonly urgency: AskUrgency;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <div className="min-w-0 space-y-3">
      <fieldset disabled={refusal !== undefined}>
        <legend className={`text-sm font-medium ${textSecondaryOnSurface}`}>Urgency</legend>
        <div className="mt-1 flex flex-wrap gap-1">
          <PaletteScope name={tooltips ? null : "page"}>
            {ASK_URGENCIES_ASCENDING.map((value) => (
              <Chip
                data-control={CONTROL.chip}
                key={value}
                label={URGENCY_LABELS[value]}
                onClick={() => onUrgencyChange(value)}
                selected={urgency === value}
                tone={value === "blocking" ? "danger" : "muted"}
              />
            ))}
          </PaletteScope>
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
            <Button onClick={onAddOption} variant="link" wrap {...refusedFor(refusal)}>
              Add option
            </Button>
          </div>
        </div>
        {children}
      </section>
    </div>
  );
}
