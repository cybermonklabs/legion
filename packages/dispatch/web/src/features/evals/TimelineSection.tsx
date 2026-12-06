import { lazy, type ReactNode, Suspense, useId, useRef, useState } from "react";

import { ARM_ON_PRESS, useFocusPlace } from "../../components/focus-place";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkText, secondaryButtonCompact, textPrimaryOnCanvas } from "../../theme/shell-classes";
import type { BrushWindow } from "./evals-url";
import type { TimelineState } from "./OpenTimeline";
import type { EvalsScope } from "./useEvalsViews";

/** The open merge timeline, loaded once the reader opens it (`OpenTimeline`). */
const OpenTimeline = lazy(() =>
  import("./OpenTimeline").then((module) => ({ default: module.OpenTimeline }))
);

/**
 * The tab's merge timeline section (dispatch://INFRA-2918/spec R13, R6, R7; plan D8). Closed on
 * the first paint: it subscribes nothing, holds no row and loads none of the open timeline's code
 * until the reader opens it (`OpenTimeline`, dispatch://INFRA-2918), and closing it lets its
 * view go. While the brush is set, the section says so and clears it, whether open or closed,
 * since the brush sets the target cards' days too.
 */
export function TimelineSection({
  brush,
  onBrush,
  project,
  scope,
  unserved = false,
}: {
  /** The brush the URL holds, which the target cards read too. */
  brush: BrushWindow | null;
  onBrush: (brush: BrushWindow | null) => void;
  project: string;
  scope: EvalsScope;
  /** Whether the server refused one of the tab's views as a frame it cannot read. */
  unserved?: boolean;
}): ReactNode {
  const headingId = useId();
  const [open, setOpen] = useState(false);
  const [state, setState] = useState<TimelineState>("subscribed");
  const toggle = useRef<HTMLButtonElement>(null);
  const brushLine = useRef<HTMLParagraphElement>(null);
  // **clear brush window** goes with the brush it clears, and the focus it held goes to the
  // control now at its place in the brush line, which holds no other, else to the timeline toggle
  // on the line above while any part of it is in the reader's sight, scrolled the least distance
  // that shows it whole, else to the main content's own stop with no scroll (`useFocusPlace`). So
  // a reader scrolled below the toggle is not pulled back up to it.
  const noteFocus = useFocusPlace(
    (element) => (brushLine.current?.contains(element) ? brushLine.current : null),
    () => toggle.current
  );
  return (
    <section
      aria-labelledby={headingId}
      className="flex flex-col gap-2"
      data-section="timeline"
      data-state={open ? state : "closed"}
    >
      {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the brush line took the focus, for the hand-off when a commit takes that control away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside this heading (`armOnPress`), so the div needs no role of its own. */}
      <div
        className="flex flex-wrap items-center gap-x-3 gap-y-1"
        {...ARM_ON_PRESS}
        onFocus={noteFocus}
      >
        <h2 className={`text-[15px] font-semibold ${textPrimaryOnCanvas}`} id={headingId}>
          Merge timeline
        </h2>
        <button
          aria-expanded={open}
          className={secondaryButtonCompact}
          onClick={() => {
            setState("subscribed");
            setOpen(!open);
          }}
          ref={toggle}
          type="button"
        >
          {open ? "Hide the merge timeline" : "Show the merge timeline"}
        </button>
        {brush === null ? null : (
          <p className={`basis-full text-xs ${textMutedOnCanvas}`} ref={brushLine}>
            {`Brushed ${new Date(brush.start).toLocaleString()} to ${new Date(brush.end).toLocaleString()}`}
            <button
              className={`ml-3 underline ${linkText}`}
              onClick={() => onBrush(null)}
              type="button"
            >
              clear brush window
            </button>
          </p>
        )}
      </div>
      {open ? (
        <Suspense
          fallback={
            <p className={`text-sm ${textMutedOnCanvas}`} role="status">
              Merge timeline: loading…
            </p>
          }
        >
          <OpenTimeline
            brush={brush}
            onBrush={onBrush}
            onState={setState}
            project={project}
            scope={scope}
            unserved={unserved}
          />
        </Suspense>
      ) : null}
    </section>
  );
}
