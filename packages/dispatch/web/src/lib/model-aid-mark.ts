import { useLayoutEffect, useRef } from "react";

import { rumMark } from "./rum";
import { type ModelAid, TIMING_MARK } from "./timing-contract";

/** What a component draws of a press at one render: the press still out, the press still out with
 *  part of its words drawn (a model's draft), its words, its failure, or none of them, as before
 *  any press. */
export type ModelAidShowing = "running" | "draft" | "words" | "failure" | "idle";

/** One press of a model aid, stamped with `performance.now()` as the person pressed: a new object
 *  is a new press, and every component that draws the same press draws the same object. A press of
 *  Rewrite says whether it gave the person's own instructions (`instructions`), which its action
 *  carries; a press of Define carries none. */
export interface ModelAidPress {
  readonly at: number;
  readonly instructions?: boolean;
}

/** What the press's action says of the press beside its aid and its outcome: whether a press of
 *  Rewrite gave instructions, where it says. */
function pressFields(press: ModelAidPress): { instructions?: boolean } {
  return press.instructions === undefined ? {} : { instructions: press.instructions };
}

/** The presses whose one action was sent, by any component: a popover opened again on a press
 *  still out draws the press its first opening ended, and must not measure it again. */
const endedPresses = new WeakSet<ModelAidPress>();

interface OpenPress {
  readonly press: ModelAidPress;
  /** A render drew the press still out: a state drawn before it is what an earlier press left. */
  running: boolean;
  /** When a render first drew part of the press's words, its first word. */
  firstWordAt?: number;
}

/**
 * Sends the page's one `dispatch.model-aid` action for each press of `aid` (`press`) that a
 * component draws (`showing`): `shown` at the first layout render that draws its words after a
 * render drew it still out, timed from the press to the first render that drew any of its words,
 * a draft's or the whole answer's, and to that render; `failed` at the first such render that
 * draws its failure; `abandoned` when another press, no press, or the component's unmount comes
 * first. Each action carries what the press says of itself (`pressFields`). A press that ended is
 * never measured again, by this component or another.
 */
export function useModelAidMark(
  aid: ModelAid,
  press: ModelAidPress | undefined,
  showing: ModelAidShowing
): void {
  const open = useRef<OpenPress | undefined>(undefined);
  const mounted = useRef(false);
  useLayoutEffect(() => {
    const end = (current: OpenPress) => {
      endedPresses.add(current.press);
      open.current = undefined;
    };
    if (open.current !== undefined && open.current.press !== press) {
      const left = open.current.press;
      end(open.current);
      rumMark(TIMING_MARK.modelAid, { aid, ...pressFields(left), outcome: "abandoned" });
    }
    if (open.current === undefined && press !== undefined && !endedPresses.has(press)) {
      open.current = { press, running: false };
    }
    const current = open.current;
    if (current === undefined) return;
    if (showing === "running" || showing === "draft") {
      current.running = true;
      if (showing === "draft") current.firstWordAt ??= performance.now();
      return;
    }
    if (!current.running) return;
    if (showing === "words") {
      end(current);
      const now = performance.now();
      rumMark(TIMING_MARK.modelAid, {
        aid,
        ...pressFields(current.press),
        first_word_ms: Math.round((current.firstWordAt ?? now) - current.press.at),
        outcome: "shown",
        whole_ms: Math.round(now - current.press.at),
      });
    } else if (showing === "failure") {
      end(current);
      rumMark(TIMING_MARK.modelAid, { aid, ...pressFields(current.press), outcome: "failed" });
    }
  });
  useLayoutEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      // StrictMode runs a mount's cleanup and effect again within the same task in development
      // (`main.tsx`), so only a component still gone a microtask on was left by the person.
      queueMicrotask(() => {
        const left = open.current;
        if (mounted.current || left === undefined) return;
        endedPresses.add(left.press);
        open.current = undefined;
        rumMark(TIMING_MARK.modelAid, { aid, ...pressFields(left.press), outcome: "abandoned" });
      });
    };
  }, [aid]);
}
