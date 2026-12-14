import type { ReactNode } from "react";

import type { AskUrgency } from "../../api/types";
import { Chip } from "../../components/Chip";
import { checkboxAccent, focusRing } from "../../theme/classes";
import {
  borderStrong,
  linkHoverText,
  linkText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ASK_URGENCIES_ASCENDING } from "../inbox/ask-urgency";
import { URGENCY_LABELS } from "../inbox/inbox-words";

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
      <label className={`flex items-center gap-2 text-sm font-medium ${textSecondaryOnSurface}`}>
        {/* `aria-disabled:` styles a send's hold. `refused:` would also dim the box while a draft
            is offered, when the disabled fieldset already makes the browser dim it. */}
        <input
          aria-disabled={sending || undefined}
          checked={multiple}
          className={`size-4 rounded aria-disabled:opacity-50 ${borderStrong} ${checkboxAccent} ${focusRing}`}
          onChange={(event) => onMultipleChange(event.target.checked)}
          type="checkbox"
        />
        Allow multiple
      </label>
      <section aria-label="Options" className="space-y-2">
        <div className="flex items-center justify-between gap-3">
          <p className={`text-sm font-medium ${textSecondaryOnSurface}`}>Options</p>
          <button
            className={`text-sm font-medium ${linkText} ${linkHoverText}`}
            onClick={onAddOption}
            type="button"
          >
            Add option
          </button>
        </div>
        {children}
      </section>
    </fieldset>
  );
}
