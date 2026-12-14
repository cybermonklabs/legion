import type { ReactNode } from "react";

import { StopTrying } from "./StopTrying";

/** The line of a write past `SEND_DEADLINE_MS` that is still being tried, as every surface draws
 *  it: that it is still sending (`text`, in the surface's `tone`), as a polite status while `live`
 *  holds (and plain text otherwise, so duplicate surfaces of a resumed or sibling write do not
 *  announce twice), and Stop trying (`StopTrying`), on one line that wraps. `className` adds the
 *  surface's own place in its layout, and `marks` are the sentence's own, as a host marks the words
 *  of its page (`PageWords.pageChrome`). `sr` is the line's id in `docs/accessibility.md`. */
export function LateStatus({
  className,
  live = true,
  marks,
  onStop,
  sr,
  stopping,
  text,
  tone,
}: {
  readonly className?: string;
  readonly live?: boolean;
  readonly marks?: Readonly<Record<string, string>>;
  readonly onStop: () => void;
  readonly sr?: string;
  readonly stopping: boolean;
  readonly text: string;
  readonly tone: string;
}): ReactNode {
  return (
    <div
      className={`${className === undefined ? "" : `${className} `}flex flex-wrap items-center gap-3`}
    >
      <p className={`text-sm ${tone}`} data-sr={sr} role={live ? "status" : undefined} {...marks}>
        {text}
      </p>
      <StopTrying onStop={onStop} stopping={stopping} />
    </div>
  );
}
