import { CHOICE, CHOICE_ROW } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";
import { armHeldClick } from "../../components/held-press";
import { useLateLoad } from "../../components/late-parts";
import { loadPanelParts, usePanelParts } from "../../components/panel-parts-store";
import { QueryError } from "../../components/QueryError";
import { useFocusLossOwner } from "../../lib/focus-loss";
import { focusableIn } from "../../lib/focusable";
import { landFirstInSight } from "../../lib/land-in-sight";
import { dialogGroupLegend } from "../../theme/settings-classes";
import { EXPIRY_CHOICES, type ExpiryChoice } from "./agent-token-expiry";

export function ExpiryChoices({
  choice,
  held,
  onChoose,
}: {
  choice: ExpiryChoice;
  held: boolean;
  onChoose: (choice: ExpiryChoice) => void;
}): ReactNode {
  const parts = usePanelParts();
  const place = useRef<HTMLDivElement>(null);
  useFocusLossOwner(
    place,
    () => place.current !== null && landFirstInSight(focusableIn(place.current)) !== null
  );
  const failure = useLateLoad(parts !== undefined, loadPanelParts);
  if (parts === undefined) {
    return (
      <div className="space-y-1" ref={place}>
        <p className={dialogGroupLegend}>Expires</p>
        <div className="grid *:[grid-area:1/1]">
          <div aria-hidden="true" className={`invisible ${CHOICE_ROW}`}>
            {EXPIRY_CHOICES.map(({ id, label }) => (
              <span className={`${CHOICE} touch-floor:min-h-[44px]!`} key={id}>
                <span className="size-4 shrink-0" />
                {label}
              </span>
            ))}
          </div>
          {failure === null ? null : (
            <QueryError message="Could not load the expiry choices." {...failure} />
          )}
        </div>
      </div>
    );
  }
  const { Radio, RadioGroup } = parts;
  return (
    <div ref={place}>
      <RadioGroup<ExpiryChoice>
        label="Expires"
        onValueChange={onChoose}
        readOnly={held}
        value={choice}
      >
        {EXPIRY_CHOICES.map(({ id, label }) => (
          <Radio
            aria-disabled={held || undefined}
            key={id}
            label={label}
            onClick={held ? undefined : armHeldClick}
            value={id}
          />
        ))}
      </RadioGroup>
    </div>
  );
}
