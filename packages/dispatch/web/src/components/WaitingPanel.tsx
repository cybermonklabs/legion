import { EarlyPopoverPopup } from "@legion/design/ui";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";

import { ErrorBoundary } from "../features/shell/ErrorBoundary";
import { WAITING_PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { LOADING_HOLD_MS } from "../hooks/useLoadingHold";
import type { PanelPopoverProps } from "./PanelPopoverBody";
import { loadPanelParts } from "./panel-parts-store";
import { useWaitingPanel, type WaitingPlace } from "./useWaitingPanel";

const WAITING_MARK = { [WAITING_PANEL_ATTRIBUTE]: "" };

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
  const { box, props, waits } = useWaitingPanel(place, { loading: true });
  const { anchorRef } = place;
  const [late, setLate] = useState(false);
  const [failure, setFailure] = useState<Failure>();
  useEffect(() => {
    let waiting = true;
    const timer = setTimeout(() => setLate(true), LOADING_HOLD_MS);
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
    <EarlyPopoverPopup
      {...props}
      {...(focusOnOpen ? WAITING_MARK : undefined)}
      className={`w-[294px] ${seen ? "" : "pointer-events-none opacity-0"} ${failure === undefined ? "p-3" : "border-0 p-0!"}`}
      id={id}
      waits={waits}
    >
      <ErrorBoundary region={label === undefined ? "this panel" : `the ${label} panel`}>
        <Words failure={failure} late={late} />
      </ErrorBoundary>
    </EarlyPopoverPopup>
  );
}
