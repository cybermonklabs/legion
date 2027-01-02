import type { Agent } from "@legion/contracts";
import { Button, Checkbox } from "@legion/design/ui";
import { type ReactNode, useId, useRef } from "react";
import { useFocusPlace } from "../../../components/focus-place";
import { ARM_ON_PRESS } from "../../../lib/arm-hand-off";
import { textMutedOnCanvas } from "../../../theme/classes";
import { matchingSelection, selectionSummary } from "../selection";

/**
 * The list's select-all checkbox. Its 13 px inset lines it up with the rows' checkboxes (their
 * 1 px border plus 12 px padding). Matching means every row the filters match, folded sections
 * included, and `Clear selection` also empties the selected rows the filters hide. A selected
 * session missing from a list that is not `current` is counted as of unknown state, not as gone,
 * as the composer's chip names it. Clear selection goes with the selection it empties, and the
 * focus it held goes to the select-all checkbox before it while the reader can see it
 * (`useFocusPlace`). While no row matches, that checkbox is disabled and the header holds no
 * other control, so the header's own hand-off walks back over the main content to the nearest
 * control before the header that the reader can see and that takes no typed text: the View
 * button. The header arms its own hand-off at a press inside it (`armOnPress`).
 */
export function SelectionHeader({
  current,
  listed,
  matching,
  onClear,
  onToggle,
  selected,
}: {
  /** Whether the latest read of `listed` succeeded, so that it says who is absent (`useAgentRows`). */
  current: boolean;
  listed: readonly Agent[];
  matching: readonly Agent[];
  onClear: () => void;
  onToggle: () => void;
  selected: ReadonlySet<string>;
}): ReactNode {
  const selection = matchingSelection(listed, matching, selected, current);
  const { state } = selection;
  const header = useRef<HTMLDivElement>(null);
  const countId = useId();
  const noteFocus = useFocusPlace(
    () => header.current,
    () => null
  );
  return (
    // Reserve 44 px on touch: Clear selection does not move the list when a row is selected, and
    // the press square of the box stays clear of the search field. With a mouse alone, the header
    // stays 32 px from 768 px.
    <div
      // biome-ignore lint/plugin/literal-style: 13 px is a row's edge of 1 px and its padding of 12 px, so this box stands right above the boxes of the rows
      className="mb-2 flex min-h-11 items-center gap-x-2 px-[13px] md:min-h-8 any-pointer-coarse:min-h-11"
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={header}
      role="none"
    >
      <Checkbox
        aria-describedby={countId}
        checked={state === "all"}
        disabled={matching.length === 0}
        indeterminate={state === "some"}
        label="Select all matching agents"
        labelHidden
        onCheckedChange={() => onToggle()}
        pressSquare
      />
      <span className={`min-w-0 flex-1 text-xs ${textMutedOnCanvas}`} id={countId}>
        {selectionSummary(selection)}
      </span>
      {selected.size === 0 ? null : (
        <Button onClick={onClear} variant="secondary-compact">
          Clear selection
        </Button>
      )}
    </div>
  );
}
