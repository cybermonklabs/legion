import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useMemo, useRef } from "react";

import {
  type RetryableMutation,
  type SubmitGuard,
  useSubmitGuard,
} from "../../hooks/useSubmitGuard";
import { MODIFIER_KEYS } from "../shell/keymap";

export const SECOND_PRESS_MS = 1_000;
export const SAME_SPOT_PX = 24;
export const SAME_TOUCH_PX = 100;
const DICTATED_IN_WEBKIT = "";
const PUT_IN_WITHOUT_A_KEY: ReadonlySet<string> = new Set([
  DICTATED_IN_WEBKIT,
  "insertFromDrop",
  "insertFromPaste",
  "insertReplacementText",
]);

type PressAction = "answer" | "approve" | "ask back" | "decline" | "reply" | "retry";

const NAMES_THE_VERSION: Record<PressAction, boolean> = {
  answer: true,
  approve: true,
  "ask back": false,
  decline: false,
  reply: false,
  retry: false,
};

type Act =
  | { readonly ctrl: boolean; readonly key: string }
  | { readonly touch: boolean; readonly x: number; readonly y: number };

interface Run {
  acts: readonly [Act, ...Act[]];
}

interface Seen {
  readonly at: number;
  readonly by: Run | undefined;
}

interface Presses {
  down?: Act | undefined;
  run?: Run | undefined;
  sent?:
    | {
        readonly action?: PressAction | undefined;
        at: number;
        heldFrom?: Act | undefined;
        readonly item: string;
        left?: Act | undefined;
        readonly version?: string | null | undefined;
      }
    | undefined;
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
    const { run } = presses;
    presses.down = act;
    if (run?.acts.some((known) => isSameAct(known, act)) === true) {
      run.acts = [act, ...run.acts];
      return;
    }
    presses.run = { acts: [act] };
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
      const last = run?.acts[0];
      if (sent === undefined || last === undefined || !("key" in last)) return;
      const now = performance.now();
      if (last.key === key && now - sent.at < SECOND_PRESS_MS) sent.at = now;
    },
    true
  );
  const lift = ({ isPrimary }: PointerEvent): void => {
    if (isPrimary && presses.down !== undefined && "x" in presses.down) presses.down = undefined;
  };
  window.addEventListener("pointerup", lift, true);
  window.addEventListener("pointercancel", lift, true);
  window.addEventListener(
    "keyup",
    ({ key }) => {
      if (presses.down !== undefined && "key" in presses.down && presses.down.key === key) {
        presses.down = undefined;
      }
    },
    true
  );
  window.addEventListener("blur", () => {
    presses.down = undefined;
  });
  window.addEventListener(
    "input",
    (event) => {
      if (!event.isTrusted || !(event instanceof InputEvent)) return;
      if (!PUT_IN_WITHOUT_A_KEY.has(event.inputType)) return;
      presses.run = undefined;
      presses.sent = undefined;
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

function useItemPresses(item: string, held = false, version?: string | null) {
  const queryClient = useQueryClient();
  const came = useRef<Seen>({ at: 0, by: undefined });
  const freed = useRef<Seen>({ at: 0, by: undefined });
  const moved = useRef(Number.NEGATIVE_INFINITY);
  const named = useRef(version);
  const namedFor = useRef(item);
  const lastNamed = useRef(version);
  const downAtMove = useRef<Act | undefined>(undefined);
  const heldFrom = useRef<Act | undefined>(undefined);
  const heldBefore = useRef(false);
  const press = useMemo(() => {
    const presses = pressesIn(queryClient);
    const pressedSince = (mark: Act | undefined): boolean =>
      presses.run !== undefined && presses.run.acts[0] !== mark && presses.run.acts.length > 1;
    const start = (action?: PressAction): void => {
      const { run } = presses;
      if (run !== undefined) run.acts = [run.acts[0]];
      presses.sent = { action, at: performance.now(), item, version: named.current };
    };
    const isSecond = (action?: PressAction): boolean => {
      const { run, sent } = presses;
      const now = performance.now();
      const namesIt = action !== undefined && NAMES_THE_VERSION[action];
      if (namesIt && now - moved.current < SECOND_PRESS_MS) return true;
      if (namesIt && run !== undefined && run.acts[0] === downAtMove.current) return true;
      if (
        action !== undefined &&
        sent?.action === action &&
        sent.item === item &&
        (!namesIt || sent.version === named.current)
      ) {
        return false;
      }
      if (
        [came.current, freed.current].some(
          ({ at, by }) => run !== undefined && run === by && now - at < SECOND_PRESS_MS
        )
      ) {
        return true;
      }
      return sent !== undefined && now - sent.at < SECOND_PRESS_MS;
    };
    const seen = (mark: Act | undefined): Seen => {
      const { run, sent } = presses;
      const at = performance.now();
      if (sent?.item === item && mark !== undefined && pressedSince(mark)) {
        presses.sent = { at, item };
      }
      return { at, by: run };
    };
    return {
      came: () => {
        const { sent } = presses;
        came.current = seen(sent?.heldFrom ?? sent?.left);
        if (sent?.item !== item) return;
        sent.heldFrom = undefined;
        sent.left = undefined;
      },
      cancel: (fn: () => void) => {
        if (isSecond()) return;
        start();
        fn();
      },
      cancelled: () => start(),
      freed: () => {
        freed.current = seen(heldFrom.current);
      },
      held: () => {
        heldFrom.current = presses.run?.acts[0];
      },
      isSecond: (action: PressAction) => isSecond(action),
      leave: () => {
        const { run, sent } = presses;
        if (sent?.item !== item) return;
        sent.at = performance.now();
        sent.left = run?.acts[0];
        if (heldBefore.current) sent.heldFrom = heldFrom.current;
      },
      moved: () => {
        moved.current = performance.now();
        downAtMove.current = presses.down;
      },
      press: (action: PressAction, fn: () => void) => {
        if (isSecond(action)) return;
        start(action);
        fn();
      },
      restart: () => {
        if (presses.sent?.item === item) presses.sent.at = performance.now();
      },
      send: (action: PressAction, fn: () => void) => {
        start(action);
        fn();
      },
    };
  }, [item, queryClient]);
  useLayoutEffect(() => {
    press.came();
    return press.leave;
  }, [press]);
  useLayoutEffect(() => {
    if (!heldBefore.current && held) press.held();
    if (heldBefore.current && !held) press.freed();
    heldBefore.current = held;
  }, [held, press]);
  useLayoutEffect(() => {
    named.current = version;
    if (namedFor.current !== item) {
      namedFor.current = item;
      lastNamed.current = version;
      moved.current = Number.NEGATIVE_INFINITY;
      downAtMove.current = undefined;
      return;
    }
    if (version === undefined || version === lastNamed.current) return;
    lastNamed.current = version;
    press.moved();
  }, [item, press, version]);
  return press;
}

interface ItemPress {
  readonly cancel: (fn: () => void) => void;
  readonly press: (action: PressAction, fn: () => void) => void;
}

export function useItemPress(item: string): ItemPress {
  return useItemPresses(item);
}

export interface AskSubmitGuard extends Omit<SubmitGuard, "guard" | "retryLast"> {
  cancelled: () => void;
  guard: (action: PressAction, fn: () => void) => boolean;
  press: (action: PressAction, fn: () => void) => void;
  retryLast: (action: PressAction, mutation: RetryableMutation) => boolean;
}

export function useAskSubmitGuard(
  askId: string,
  held = false,
  version?: string | null
): AskSubmitGuard {
  const submitGuard = useSubmitGuard();
  const press = useItemPresses(askId, held, version);
  return useMemo(() => {
    const guard = (action: PressAction, fn: () => void) =>
      !press.isSecond(action) && submitGuard.guard(() => press.send(action, fn));
    return {
      guard,
      held: submitGuard.held,
      release: () => {
        submitGuard.release();
        press.restart();
      },
      press: press.press,
      cancelled: press.cancelled,
      retryLast: (action, { retry, variables }) => variables !== undefined && guard(action, retry),
    };
  }, [press, submitGuard]);
}
