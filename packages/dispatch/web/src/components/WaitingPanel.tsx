import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";

import { ErrorBoundary } from "../features/shell/ErrorBoundary";
import { PANEL_ATTRIBUTE, WAITING_PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { card } from "../theme/shell-classes";
import type { PanelPopoverProps } from "./PanelPopoverBody";
import { loadPanelParts } from "./panel-parts-store";
import { useWaitingPanel, WaitingBox, type WaitingPlace, type WaitingRules } from "./waiting-box";

const WORDS_AFTER_MS = 300;

const PANEL_MARK = { [PANEL_ATTRIBUTE]: "" };
const WAITING_MARK = { [WAITING_PANEL_ATTRIBUTE]: "" };

const RULES: WaitingRules = { escapes: () => true, makesRoom: false, movesOn: () => true };

interface Failure {
  readonly error: unknown;
}

function Words({ failure, late }: { failure: Failure | undefined; late: boolean }): ReactNode {
  if (failure !== undefined) throw failure.error;
  return <p role="status">{late ? "Loading…" : null}</p>;
}

export function WaitingPanel({
  focusOnOpen = true,
  heldFocus,
  id,
  label,
  ...place
}: WaitingPlace &
  Pick<PanelPopoverProps, "focusOnOpen" | "heldFocus" | "id" | "label">): ReactNode {
  const { box, props } = useWaitingPanel(place, RULES);
  const { anchorRef } = place;
  const [late, setLate] = useState(false);
  const [failure, setFailure] = useState<Failure>();
  useEffect(() => {
    let waiting = true;
    const timer = setTimeout(() => setLate(true), WORDS_AFTER_MS);
    loadPanelParts().catch((error: unknown) => {
      if (waiting) setFailure({ error });
    });
    return () => {
      waiting = false;
      clearTimeout(timer);
    };
  }, []);

  useLayoutEffect(() => {
    if (box === null || heldFocus === undefined) return;
    return () => {
      heldFocus.current = box.contains(document.activeElement);
    };
  }, [box, heldFocus]);
  const takesFocus = useRef(focusOnOpen);
  useLayoutEffect(() => {
    if (box === null || failure === undefined) return;
    if (takesFocus.current || document.activeElement === anchorRef.current)
      box.focus({ preventScroll: true });
  }, [anchorRef, box, failure]);

  const seen = late || failure !== undefined;
  return (
    <WaitingBox
      {...props}
      {...PANEL_MARK}
      {...(focusOnOpen ? WAITING_MARK : undefined)}
      className={`w-[294px] max-w-[calc(100vw-1rem)] ${seen ? card : "opacity-0"} ${failure === undefined ? "border p-3 text-sm" : ""}`}
      id={id}
    >
      <ErrorBoundary region={label === undefined ? "this panel" : `the ${label} panel`}>
        <Words failure={failure} late={late} />
      </ErrorBoundary>
    </WaitingBox>
  );
}
