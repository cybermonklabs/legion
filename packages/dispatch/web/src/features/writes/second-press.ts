import { notifyManager, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useMemo, useRef, useSyncExternalStore } from "react";

import { inboxKey } from "../../api/queries";
import {
  type RetryableMutation,
  type SubmitGuard,
  useSubmitGuard,
} from "../../hooks/useSubmitGuard";
import { MODIFIER_KEYS } from "../../lib/modifier-keys";
import { useCardReadHold, useReadLanding } from "./read-hold";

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

export type PressAction =
  | "answer"
  | "approve"
  | "ask reply"
  | "decline"
  | "reply"
  | "retry"
  | "take back";

export interface HeldPress {
  readonly action: PressAction;
  readonly because: "came" | "edited" | "version";
  readonly item: string;
}

const NAMES_THE_VERSION: Record<PressAction, boolean> = {
  answer: true,
  approve: true,
  "ask reply": false,
  decline: false,
  reply: false,
  retry: false,
  "take back": false,
};

type Act = { readonly on?: Element | undefined } & (
  | { readonly ctrl: boolean; readonly key: string }
  | { readonly touch: boolean; readonly x: number; readonly y: number }
);

interface Spot {
  readonly x: number;
  readonly y: number;
}

const CONTROLS = "a[href], button, input, select, summary, textarea, [role='button']";

function boxOf(on: Element | undefined): DOMRect | undefined {
  const box = (on?.closest(CONTROLS) ?? on)?.getBoundingClientRect();
  return box !== undefined && box.width > 0 && box.height > 0 ? box : undefined;
}

function spotOf(act: Act | undefined): Spot | undefined {
  if (act === undefined) return undefined;
  if ("x" in act) return { x: act.x, y: act.y };
  const box = boxOf(act.on);
  return box && { x: box.left + box.width / 2, y: box.top + box.height / 2 };
}

function standsOn(act: Act | undefined, spot: Spot | undefined): boolean {
  const box = boxOf(act?.on);
  if (box === undefined || spot === undefined) return false;
  return spot.x >= box.left && spot.x <= box.right && spot.y >= box.top && spot.y <= box.bottom;
}

interface Run {
  acts: readonly [Act, ...Act[]];
}

interface Seen {
  readonly at: number;
  readonly by: Run | undefined;
}

interface Landed {
  readonly action?: PressAction | undefined;
  readonly timer: ReturnType<typeof setTimeout>;
}

interface Presses {
  down?: Act | undefined;
  fading?: boolean;
  held?: HeldPress | undefined;
  readonly heard: Set<() => void>;
  readonly landed: Map<string, Landed>;
  readonly refused: Map<string, { readonly version: string | null }>;
  run?: Run | undefined;
  sent?:
    | {
        readonly action?: PressAction | undefined;
        at: number;
        readonly documents?: string | undefined;
        heldFrom?: Act | undefined;
        readonly item: string;
        left?: Act | undefined;
        readonly spot?: Spot | undefined;
        startedBy: "draw" | "press";
        readonly version?: string | null | undefined;
      }
    | undefined;
}

const pressesOf = new WeakMap<QueryClient, Presses>();

function showHeld(presses: Presses, held: HeldPress | undefined): void {
  presses.fading = false;
  const shown = presses.held;
  if (
    shown?.item === held?.item &&
    shown?.action === held?.action &&
    shown?.because === held?.because
  ) {
    return;
  }
  presses.held = held;
  for (const heard of presses.heard) heard();
}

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
  const presses: Presses = { heard: new Set(), landed: new Map(), refused: new Map() };
  pressesOf.set(queryClient, presses);
  const note = (act: Act): void => {
    const { run } = presses;
    presses.down = act;
    if ("x" in act) presses.fading = presses.held !== undefined;
    if (run?.acts.some((known) => isSameAct(known, act)) === true) {
      run.acts = [act, ...run.acts];
      return;
    }
    presses.run = { acts: [act] };
    presses.sent = undefined;
    presses.fading = presses.held !== undefined;
  };
  const settle = (): void => {
    if (presses.fading === true) showHeld(presses, undefined);
  };
  window.addEventListener("click", settle);
  window.addEventListener("keydown", settle);
  window.addEventListener(
    "pointerdown",
    ({ clientX, clientY, isPrimary, pointerType, target }) => {
      const on = target instanceof Element ? target : undefined;
      if (isPrimary) note({ on, touch: pointerType === "touch", x: clientX, y: clientY });
    },
    true
  );
  window.addEventListener(
    "keydown",
    ({ ctrlKey, key, metaKey, repeat, target }) => {
      if (MODIFIER_KEYS[key] === true) return;
      const { run, sent } = presses;
      if (!repeat) {
        note({ ctrl: ctrlKey || metaKey, key, on: target instanceof Element ? target : undefined });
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
      showHeld(presses, undefined);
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

function useHeard(presses: Presses): (heard: () => void) => () => void {
  return useMemo(
    () => (heard: () => void) => {
      presses.heard.add(heard);
      return () => presses.heard.delete(heard);
    },
    [presses]
  );
}

export function useHeldPress(item: string): HeldPress | undefined {
  const presses = pressesIn(useQueryClient());
  const held = useSyncExternalStore(useHeard(presses), () => presses.held);
  return held?.item === item ? held : undefined;
}

export function useRefusedVersion(item: string): string | null | undefined {
  const presses = pressesIn(useQueryClient());
  return useSyncExternalStore(useHeard(presses), () => presses.refused.get(item)?.version);
}

export function readAfterRefusal(
  queryClient: QueryClient,
  item: string,
  version: string | null
): void {
  const presses = pressesIn(queryClient);
  const refusal = { version };
  presses.refused.set(item, refusal);
  for (const heard of presses.heard) heard();
  void Promise.allSettled([
    queryClient.invalidateQueries({ queryKey: ["ask-thread", item] }),
    queryClient.invalidateQueries({ queryKey: inboxKey }),
  ]).then(() =>
    notifyManager.schedule(() => {
      if (presses.refused.get(item) !== refusal) return;
      presses.refused.delete(item);
      for (const heard of presses.heard) heard();
    })
  );
}

function useItemPresses(item: string, held = false, version?: string | null, documents?: string) {
  const queryClient = useQueryClient();
  const came = useRef<Seen>({ at: 0, by: undefined });
  const freed = useRef<Seen>({ at: 0, by: undefined });
  const moved = useRef(Number.NEGATIVE_INFINITY);
  const named = useRef(version);
  const namedFor = useRef(item);
  const lastNamed = useRef(version);
  const drawn = useRef(documents);
  const drawnAtMove = useRef(documents);
  const movedBecause = useRef<"edited" | "version">("edited");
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
      presses.sent = {
        action,
        at: performance.now(),
        documents: drawn.current,
        item,
        spot: spotOf(run?.acts[0]),
        startedBy: "press",
        version: named.current,
      };
      showHeld(presses, undefined);
    };
    const heldBecause = (action?: PressAction): HeldPress["because"] | "own" | undefined => {
      const { run, sent } = presses;
      const now = performance.now();
      const namesIt = action !== undefined && NAMES_THE_VERSION[action];
      if (namesIt && now - moved.current < SECOND_PRESS_MS) return movedBecause.current;
      if (namesIt && run !== undefined && run.acts[0] === downAtMove.current) {
        return movedBecause.current;
      }
      if (
        action !== undefined &&
        sent?.action === action &&
        sent.item === item &&
        (!namesIt || sent.version === named.current)
      ) {
        return undefined;
      }
      const within = ({ at, by }: Seen) =>
        run !== undefined && run === by && now - at < SECOND_PRESS_MS;
      if (within(came.current) || within(freed.current)) return "came";
      if (sent === undefined || now - sent.at >= SECOND_PRESS_MS) return undefined;
      if (sent.startedBy === "draw") return "came";
      if (sent.item !== item) return standsOn(run?.acts[0], sent.spot) ? "came" : "own";
      if (action !== undefined && sent.action === action) {
        return sent.documents === drawn.current ? "edited" : "version";
      }
      return "own";
    };
    const isSecond = (action?: PressAction): boolean => {
      const because = heldBecause(action);
      if (because === "own") showHeld(presses, undefined);
      else if (because !== undefined && action !== undefined) {
        showHeld(presses, { action, because, item });
      }
      return because !== undefined;
    };
    const seen = (mark: Act | undefined): Seen => {
      const { run, sent } = presses;
      const at = performance.now();
      if (sent?.item === item && mark !== undefined && pressedSince(mark)) {
        presses.sent = { at, item, startedBy: "draw" };
      }
      return { at, by: run };
    };
    return {
      came: () => {
        const { sent } = presses;
        came.current = seen(sent?.heldFrom ?? sent?.left);
        if (sent?.item !== item) return;
        if (sent.left !== undefined) sent.startedBy = "draw";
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
        if (presses.held?.item === item) showHeld(presses, undefined);
        const { run, sent } = presses;
        if (sent?.item !== item) return;
        const now = performance.now();
        if (now - sent.at >= SECOND_PRESS_MS) sent.startedBy = "draw";
        sent.at = now;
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
      restart: (): { readonly action?: PressAction | undefined } | undefined => {
        const { sent } = presses;
        if (sent?.item !== item) return undefined;
        sent.at = performance.now();
        sent.startedBy = "press";
        return { action: sent.action };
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
  const landing = useReadLanding();
  const landed = useRef(landing);
  useLayoutEffect(() => {
    if (landed.current === landing) return;
    landed.current = landing;
    press.came();
  }, [landing, press]);
  useLayoutEffect(() => {
    if (!heldBefore.current && held) press.held();
    if (heldBefore.current && !held) press.freed();
    heldBefore.current = held;
  }, [held, press]);
  useLayoutEffect(() => {
    named.current = version;
    drawn.current = documents;
    if (namedFor.current !== item) {
      namedFor.current = item;
      lastNamed.current = version;
      drawnAtMove.current = documents;
      moved.current = Number.NEGATIVE_INFINITY;
      downAtMove.current = undefined;
      return;
    }
    if (version === undefined || version === lastNamed.current) return;
    lastNamed.current = version;
    movedBecause.current = documents === drawnAtMove.current ? "edited" : "version";
    drawnAtMove.current = documents;
    press.moved();
  }, [documents, item, press, version]);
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
  /** One write at a time, with no test for a second press, for a control that draws no held-press
   *  words and is held, busy, while holds(action) says so; like a guarded write, it starts the
   *  card's hold as it settles (release). */
  send: (action: PressAction, fn: () => void) => boolean;
  /** For SECOND_PRESS_MS after a write of this item settles, landed or refused, whichever guard of
   *  the item sent it, a press of another action would be taken for a second press of the first:
   *  true for those actions, and, asked of no action, for a control that writes nothing; the card
   *  holds their controls, busy, until then. */
  readonly holds: (action?: PressAction) => boolean;
}

function holdAfterWrite(presses: Presses, item: string, action: PressAction | undefined): void {
  clearTimeout(presses.landed.get(item)?.timer);
  const timer = setTimeout(() => {
    if (presses.landed.get(item)?.timer !== timer) return;
    presses.landed.delete(item);
    for (const heard of presses.heard) heard();
  }, SECOND_PRESS_MS);
  presses.landed.set(item, { action, timer });
  for (const heard of presses.heard) heard();
}

export function useAskSubmitGuard(
  askId: string,
  held = false,
  version?: string | null,
  documents?: string
): AskSubmitGuard {
  const readHeld = useCardReadHold();
  const submitGuard = useSubmitGuard();
  const press = useItemPresses(askId, held, version, documents);
  const presses = pressesIn(useQueryClient());
  const landed = useSyncExternalStore(useHeard(presses), () => presses.landed.get(askId));
  const guarded = useMemo(() => {
    const guard = (action: PressAction, fn: () => void) =>
      !readHeld() && !press.isSecond(action) && submitGuard.guard(() => press.send(action, fn));
    return {
      guard,
      held: submitGuard.held,
      release: () => {
        submitGuard.release();
        const write = press.restart();
        if (write !== undefined) holdAfterWrite(presses, askId, write.action);
      },
      press: (action: PressAction, fn: () => void) => {
        if (!readHeld()) press.press(action, fn);
      },
      send: (action: PressAction, fn: () => void) =>
        !readHeld() && submitGuard.guard(() => press.send(action, fn)),
      cancelled: press.cancelled,
      retryLast: (action: PressAction, { retry, variables }: RetryableMutation) =>
        variables !== undefined && guard(action, retry),
    };
  }, [askId, press, presses, readHeld, submitGuard]);
  return useMemo(
    () => ({
      ...guarded,
      holds: (action?: PressAction) =>
        landed !== undefined && (action === undefined || landed.action !== action),
    }),
    [guarded, landed]
  );
}
