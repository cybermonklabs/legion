import { type ReactNode, useEffect, useRef, useState } from "react";
import { heldField } from "../../components/held-press";
import { loadPanelParts, usePanelParts } from "../../components/panel-parts-store";
import { QueryError } from "../../components/QueryError";
import { useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useFocusLossOwner } from "../../lib/focus-loss";
import { focusableIn } from "../../lib/focusable";
import { landFirstInSight } from "../../lib/land-in-sight";

export function ComposerAllowMultiple({
  multiple,
  onMultipleChange,
  refusal,
  sending,
}: {
  readonly multiple: boolean;
  readonly onMultipleChange: (multiple: boolean) => void;
  readonly refusal: string | undefined;
  readonly sending: boolean;
}): ReactNode {
  const parts = usePanelParts();
  const tooltips = useTooltips();
  const place = useRef<HTMLDivElement>(null);
  const [load, setLoad] = useState<"first" | "failed" | "again">("first");
  useFocusLossOwner(
    place,
    () => place.current !== null && landFirstInSight(focusableIn(place.current)) !== null
  );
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
  return (
    <div className="flex min-h-9 items-center md:min-h-7 touch-floor:min-h-[44px]" ref={place}>
      {parts !== undefined ? (
        <parts.Checkbox
          aria-description={refusal}
          aria-disabled={sending || refusal !== undefined || undefined}
          checked={multiple}
          label="Allow multiple"
          onCheckedChange={(checked) => {
            if (refusal === undefined) onMultipleChange(checked);
          }}
          onKeyDown={(event) => submitOnModifiedEnter(event)}
          onKeyDownCapture={heldField(sending).onKeyDownCapture}
          tabIndex={refusal === undefined ? undefined : -1}
          title={tooltips ? refusal : undefined}
          weight="medium"
        />
      ) : load === "first" ? null : (
        <QueryError
          message="Could not load Allow multiple."
          onRetry={() => setLoad("again")}
          retrying={load === "again"}
        />
      )}
    </div>
  );
}
