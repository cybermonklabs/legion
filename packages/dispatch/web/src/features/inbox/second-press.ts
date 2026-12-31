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

interface Presses {
  run?: Act;
  sent?: { readonly askId: string | undefined; readonly by: Act; at: number } | undefined;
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
  const presses: Presses = {};
  pressesOf.set(queryClient, presses);
  const note = (act: Act): void => {
    if (presses.run !== undefined && isSameAct(presses.run, act)) return;
    presses.run = act;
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
      const { sent } = presses;
      if (!repeat) note({ ctrl: ctrlKey || metaKey, key });
      else if (sent !== undefined && "key" in sent.by && sent.by.key === key) {
        sent.at = performance.now();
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

export interface AskSubmitGuard extends SubmitGuard {
  press: (fn: () => void) => void;
  cancelled: () => void;
}

export function useAskSubmitGuard(askId: string): AskSubmitGuard {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const came = useRef<{ readonly at: number; readonly by: Act | undefined }>({
    at: 0,
    by: undefined,
  });
  const press = useMemo(() => {
    const presses = pressesIn(queryClient);
    const start = (sender: string | undefined) => {
      const by = presses.run;
      presses.sent = by === undefined ? undefined : { askId: sender, at: performance.now(), by };
    };
    return {
      came: () => {
        came.current = { at: performance.now(), by: presses.run };
      },
      isSecond: () => {
        const { run, sent } = presses;
        const now = performance.now();
        const justCame = now - came.current.at < SECOND_PRESS_MS;
        if (justCame && run !== undefined && run === came.current.by) return true;
        if (sent === undefined || sent.askId === askId) return false;
        return justCame || now - sent.at < SECOND_PRESS_MS;
      },
      restart: () => {
        if (presses.sent?.askId === askId) presses.sent.at = performance.now();
      },
      send: (fn: () => void) => {
        start(askId);
        fn();
      },
      cancelled: () => start(undefined),
    };
  }, [askId, queryClient]);
  useLayoutEffect(() => {
    press.came();
    return press.restart;
  }, [press]);
  return useMemo(() => {
    const guard = (fn: () => void) => !press.isSecond() && submitGuard.guard(() => press.send(fn));
    return {
      guard,
      held: submitGuard.held,
      release: () => {
        submitGuard.release();
        press.restart();
      },
      press: (fn) => {
        if (!press.isSecond()) press.send(fn);
      },
      cancelled: press.cancelled,
      retryLast: ({ retry, variables }) => variables !== undefined && guard(retry),
    };
  }, [press, submitGuard]);
}
