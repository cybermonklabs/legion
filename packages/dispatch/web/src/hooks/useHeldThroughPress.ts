import { useEffect, useRef, useState } from "react";

const HEARD = ["pointerdown", "pointermove", "pointerup", "pointercancel", "contextmenu", "click"];
export const LATEST_TAP_CLICK_MS = 1_000;

export type HeldPress = Pick<PointerEvent, "pointerId" | "pointerType">;

interface Following {
  readonly press: (press: HeldPress) => void;
  readonly stop: () => void;
}

function followPresses(letGo: () => void): Following {
  const down = new Map<number, string>();
  const awaited = new Map<number, number>();
  let release: number | undefined;
  const settle = () => {
    window.clearTimeout(release);
    release = down.size + awaited.size > 0 ? undefined : window.setTimeout(letGo, 0);
  };
  const stopWaiting = (id: number) => {
    window.clearTimeout(awaited.get(id));
    awaited.delete(id);
    settle();
  };
  const end = (id: number, clickFollows: boolean) => {
    const pointerType = down.get(id);
    down.delete(id);
    stopWaiting(id);
    if (!clickFollows || pointerType === "mouse") return;
    awaited.set(id, window.setTimeout(stopWaiting, LATEST_TAP_CLICK_MS, id));
  };
  const endAll = () => {
    for (const id of [...down.keys(), ...awaited.keys()]) end(id, false);
    settle();
  };
  const heard = (event: Event) => {
    if (!(event instanceof MouseEvent)) return;
    const id = event instanceof PointerEvent ? event.pointerId : Number.NaN;
    const touch = event instanceof PointerEvent && event.pointerType === "touch";
    const first = event instanceof PointerEvent && (!touch || event.isPrimary);
    const hovering = event.buttons === 0 && ["mouse", "pen"].includes(down.get(id) ?? "");
    if (event.type === "click" && event.detail > 0) {
      for (const each of awaited.has(id) ? [id] : [...awaited.keys()]) stopWaiting(each);
    } else if (event.type === "pointerdown" && first) {
      for (const [each, pointerType] of down)
        if ((pointerType === "touch") === touch) end(each, false);
    } else if (event.type === "pointermove" && hovering) {
      end(id, false);
    } else if (event.type === "pointerup" && down.has(id)) {
      end(id, true);
    } else if (event.type === "pointercancel" || event.type === "contextmenu") {
      if (Number.isNaN(id)) endAll();
      else end(id, false);
    }
    settle();
  };
  const stop = () => {
    window.clearTimeout(release);
    for (const due of awaited.values()) window.clearTimeout(due);
    for (const type of HEARD) window.removeEventListener(type, heard, true);
    window.removeEventListener("blur", endAll);
  };
  for (const type of HEARD) window.addEventListener(type, heard, true);
  window.addEventListener("blur", endAll);
  const press = ({ pointerId, pointerType }: HeldPress) => {
    stopWaiting(pointerId);
    down.set(pointerId, pointerType);
    settle();
  };
  return { press, stop };
}

export function useHeldThroughPress<T>(current: T): {
  readonly drawn: T;
  readonly held: boolean;
  readonly holdThroughPress: (press: HeldPress) => void;
} {
  const [held, setHeld] = useState<{ readonly drawn: T }>();
  const { drawn } = held ?? { drawn: current };
  const following = useRef<Following | undefined>(undefined);
  const holdThroughPress = (press: HeldPress) => {
    if (following.current === undefined) {
      setHeld({ drawn });
      following.current = followPresses(() => {
        following.current?.stop();
        following.current = undefined;
        setHeld(undefined);
      });
    }
    following.current.press(press);
  };
  useEffect(() => () => following.current?.stop(), []);
  return { drawn, held: held !== undefined, holdThroughPress };
}
