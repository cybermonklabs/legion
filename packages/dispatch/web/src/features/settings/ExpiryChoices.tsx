import { CHOICE, CHOICE_ROW } from "@legion/design/ui";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { focusableIn, landFirstInSight, useFocusLossOwner } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { loadPanelParts, usePanelParts } from "../../components/panel-parts-store";
import { QueryError } from "../../components/QueryError";
import { EXPIRY_CHOICES, type ExpiryChoice } from "./agent-token-expiry";
import { dialogGroupLegend } from "./classes";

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
  const [load, setLoad] = useState<"first" | "failed" | "again">("first");
  useEffect(() => {
    if (parts !== undefined || load === "failed") return;
    let drawn = true;
    loadPanelParts().catch(() => {
      if (drawn) setLoad("failed");
    });
    return () => {
      drawn = false;
    };
  }, [load, parts]);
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
          {load === "first" ? null : (
            <QueryError
              message="Could not load the expiry choices."
              onRetry={() => setLoad("again")}
              retrying={load === "again"}
            />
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
