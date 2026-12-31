import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useMemo, useRef } from "react";

import { LONE_MODIFIERS } from "../../components/focus-place";
import { type SubmitGuard, useSubmitGuard } from "../../hooks/useSubmitGuard";

const SECOND_PRESS_MS = 1_000;
const SAME_SPOT_PX = 24;

type Act =
  | { readonly ctrl: boolean; readonly key: string }
  | { readonly touch: boolean; readonly x: number; readonly y: number };

interface Presses {
  latest?: Act;
  sent?: { readonly askId: string | undefined; readonly by: Act; at: number } | undefined;
}

const pressesOf = new WeakMap<QueryClient, Presses>();

const isTouch = (act: Act | undefined): boolean => act !== undefined && "x" in act && act.touch;

function isSameAct(first: Act, second: Act): boolean {
  if (isTouch(first) && isTouch(second)) return true;
  if ("key" in first) {
    return "key" in second && first.key === second.key && first.ctrl === second.ctrl;
  }
  return "x" in second && Math.hypot(second.x - first.x, second.y - first.y) <= SAME_SPOT_PX;
}

function pressesIn(queryClient: QueryClient): Presses {
  const known = pressesOf.get(queryClient);
  if (known !== undefined) return known;
  const presses: Presses = {};
  pressesOf.set(queryClient, presses);
  const note = (act: Act): void => {
    presses.latest = act;
    if (presses.sent !== undefined && !isSameAct(presses.sent.by, act)) presses.sent = undefined;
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
      if (LONE_MODIFIERS[key] === true) return;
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

export interface AskSubmitGuard extends SubmitGuard {
  cancelled: () => void;
  press: (fn: () => void) => void;
}

export function useAskSubmitGuard(askId: string): AskSubmitGuard {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const came = useRef(0);
  const press = useMemo(() => {
    const presses = pressesIn(queryClient);
    const pressedFor = (sentId: string | undefined): void => {
      const by = presses.latest;
      presses.sent = by === undefined ? undefined : { askId: sentId, at: performance.now(), by };
    };
    return {
      cancelled: () => pressedFor(undefined),
      isSecond: () => {
        const { latest, sent } = presses;
        const now = performance.now();
        if (isTouch(latest) && now - came.current < SECOND_PRESS_MS) return true;
        if (sent === undefined || sent.askId === askId) return false;
        return now - Math.max(sent.at, came.current) < SECOND_PRESS_MS;
      },
      restart: () => {
        if (presses.sent?.askId === askId) presses.sent.at = performance.now();
      },
      send: (fn: () => void) => {
        pressedFor(askId);
        fn();
      },
    };
  }, [askId, queryClient]);
  useLayoutEffect(() => {
    came.current = performance.now();
    return press.restart;
  }, [press]);
  return useMemo(() => {
    const guard = (fn: () => void) => !press.isSecond() && submitGuard.guard(() => press.send(fn));
    return {
      cancelled: press.cancelled,
      guard,
      held: submitGuard.held,
      release: () => {
        submitGuard.release();
        press.restart();
      },
      press: (fn) => {
        if (!press.isSecond()) press.send(fn);
      },
      retryLast: ({ retry, variables }) => variables !== undefined && guard(retry),
    };
  }, [press, submitGuard]);
}
