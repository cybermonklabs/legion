import { useLayoutEffect, useRef } from "react";

import { rumMark } from "./rum";
import { type ModelAid, TIMING_MARK } from "./timing-contract";

export type ModelAidShowing = "running" | "draft" | "words" | "failure" | "idle";

export interface ModelAidPress {
  readonly at: number;
}

const endedPresses = new WeakSet<ModelAidPress>();

interface OpenPress {
  readonly press: ModelAidPress;
  running: boolean;
  firstWordAt?: number;
}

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
      end(open.current);
      rumMark(TIMING_MARK.modelAid, { aid, outcome: "abandoned" });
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
        first_word_ms: Math.round((current.firstWordAt ?? now) - current.press.at),
        outcome: "shown",
        whole_ms: Math.round(now - current.press.at),
      });
    } else if (showing === "failure") {
      end(current);
      rumMark(TIMING_MARK.modelAid, { aid, outcome: "failed" });
    }
  });
  useLayoutEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      queueMicrotask(() => {
        const left = open.current;
        if (mounted.current || left === undefined) return;
        endedPresses.add(left.press);
        open.current = undefined;
        rumMark(TIMING_MARK.modelAid, { aid, outcome: "abandoned" });
      });
    };
  }, [aid]);
}
