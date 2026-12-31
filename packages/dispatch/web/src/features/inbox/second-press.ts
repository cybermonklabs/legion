import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useMemo, useRef } from "react";

import { type SubmitGuard, useSubmitGuard } from "../../hooks/useSubmitGuard";
import { MODIFIER_KEYS } from "../shell/keymap";

const SECOND_PRESS_MS = 1_000;
const SAME_SPOT_PX = 24;
const SAME_TOUCH_PX = 100;

type Act =
  | { readonly ctrl: boolean; readonly key: string }
  | { readonly touch: boolean; readonly x: number; readonly y: number };

interface Run {
  acted: readonly Act[];
  last: Act;
}

interface Presses {
  liveAt: number;
  run?: Run;
  sent?: { readonly item: string; readonly repeats: boolean; at: number } | undefined;
}

const pressesOf = new WeakMap<QueryClient, Presses>();

function isSameAct(first: Act, second: Act): boolean {
  if ("key" in first) {
    return "key" in second && first.key === second.key && first.ctrl === second.ctrl;
  }
  if (!("x" in second)) return false;
  const apart = Math.hypot(second.x - first.x, second.y - first.y);
  return apart <= (second.touch ? SAME_TOUCH_PX : SAME_SPOT_PX);
}

function pressesIn(queryClient: QueryClient): Presses {
  const known = pressesOf.get(queryClient);
  if (known !== undefined) return known;
  const presses: Presses = { liveAt: 0 };
  pressesOf.set(queryClient, presses);
  const note = (act: Act): void => {
    const { liveAt, run } = presses;
    const now = performance.now();
    if (
      run !== undefined &&
      now - liveAt < SECOND_PRESS_MS &&
      [run.last, ...run.acted].some((known) => isSameAct(known, act))
    ) {
      run.last = act;
      return;
    }
    presses.run = { acted: [act], last: act };
    presses.liveAt = now;
    presses.sent = undefined;
  };
  window.addEventListener(
    "pointerdown",
    ({ clientX, clientY, isPrimary, pointerType }) => {
      if (isPrimary) note({ touch: pointerType === "touch", x: clientX, y: clientY });
    },
    true
  );
  window.addEventListener(
    "keydown",
    ({ ctrlKey, key, metaKey, repeat }) => {
      if (MODIFIER_KEYS[key] === true) return;
      const { run, sent } = presses;
      if (!repeat) {
        note({ ctrl: ctrlKey || metaKey, key });
        return;
      }
      if (sent === undefined || run === undefined || !("key" in run.last)) return;
      const now = performance.now();
      if (run.last.key === key && now - sent.at < SECOND_PRESS_MS) {
        sent.at = now;
        presses.liveAt = now;
      }
    },
    true
  );
  return presses;
}

export function useNotedPresses(): void {
  const queryClient = useQueryClient();
  useLayoutEffect(() => {
    pressesIn(queryClient);
  }, [queryClient]);
}

function useItemPresses(item: string) {
  const queryClient = useQueryClient();
  const came = useRef<{ readonly at: number; readonly by: Run | undefined }>({
    at: 0,
    by: undefined,
  });
  const press = useMemo(() => {
    const presses = pressesIn(queryClient);
    const start = (repeats: boolean): void => {
      const { run } = presses;
      if (run !== undefined) run.acted = [run.last];
      presses.liveAt = performance.now();
      presses.sent = { at: presses.liveAt, item, repeats };
    };
    const isSecond = (repeats: boolean): boolean => {
      const { run, sent } = presses;
      if (repeats && sent?.repeats === true && sent.item === item) return false;
      const now = performance.now();
      if (run !== undefined && run === came.current.by && now - came.current.at < SECOND_PRESS_MS) {
        return true;
      }
      return sent !== undefined && now - sent.at < SECOND_PRESS_MS;
    };
    return {
      came: () => {
        const { run } = presses;
        if (run !== undefined && !run.acted.includes(run.last)) {
          run.acted = [...run.acted, run.last];
        }
        presses.liveAt = performance.now();
        came.current = { at: presses.liveAt, by: run };
      },
      cancel: (fn: () => void) => {
        if (isSecond(false)) return;
        start(false);
        fn();
      },
      cancelled: () => start(false),
      isSecond: () => isSecond(true),
      press: (fn: () => void) => {
        if (isSecond(true)) return;
        start(true);
        fn();
      },
      restart: () => {
        if (presses.sent?.item !== item) return;
        presses.liveAt = performance.now();
        presses.sent.at = presses.liveAt;
      },
      send: (fn: () => void) => {
        start(true);
        fn();
      },
    };
  }, [item, queryClient]);
  useLayoutEffect(() => {
    press.came();
    return press.restart;
  }, [press]);
  return press;
}

interface ItemPress {
  readonly cancel: (fn: () => void) => void;
  readonly press: (fn: () => void) => void;
}

export function useItemPress(item: string): ItemPress {
  return useItemPresses(item);
}

export interface AskSubmitGuard extends SubmitGuard {
  cancelled: () => void;
  press: (fn: () => void) => void;
}

export function useAskSubmitGuard(askId: string): AskSubmitGuard {
  const submitGuard = useSubmitGuard();
  const press = useItemPresses(askId);
  return useMemo(() => {
    const guard = (fn: () => void) => !press.isSecond() && submitGuard.guard(() => press.send(fn));
    return {
      guard,
      held: submitGuard.held,
      release: () => {
        submitGuard.release();
        press.restart();
      },
      press: press.press,
      cancelled: press.cancelled,
      retryLast: ({ retry, variables }) => variables !== undefined && guard(retry),
    };
  }, [press, submitGuard]);
}
