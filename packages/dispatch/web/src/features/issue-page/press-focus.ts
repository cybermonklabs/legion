const PRESS_ENDS = ["mouseup", "dragend", "pointercancel", "keydown"] as const;

export interface Press {
  readonly pressing: boolean;
  readonly start: () => void;
}

export function trackPress({
  onEnd,
  signal,
  starts = [],
}: {
  readonly onEnd: () => void;
  readonly signal: AbortSignal;
  readonly starts?: readonly "mousedown"[];
}): Press {
  let pressing = false;
  let ending: number | undefined;
  const start = () => {
    window.clearTimeout(ending);
    pressing = true;
  };
  const ended = () => {
    if (!pressing) return;
    window.clearTimeout(ending);
    ending = window.setTimeout(() => {
      pressing = false;
      onEnd();
    }, 0);
  };
  const options = { capture: true, signal };
  for (const type of starts) window.addEventListener(type, start, options);
  for (const type of PRESS_ENDS) window.addEventListener(type, ended, options);
  signal.addEventListener("abort", () => window.clearTimeout(ending), { once: true });
  return {
    get pressing() {
      return pressing;
    },
    start,
  };
}
