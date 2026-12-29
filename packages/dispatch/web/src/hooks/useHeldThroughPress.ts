import { useEffect, useRef, useState } from "react";

const PRESS_ENDS = ["pointerup", "pointercancel", "contextmenu"] as const;
export const LATEST_TAP_CLICK_MS = 1_000;

export type HeldPress = Pick<PointerEvent, "pointerId" | "pointerType">;

export function useHeldThroughPress<T>(current: T): {
  readonly drawn: T;
  readonly held: boolean;
  readonly holdThroughPress: (press: HeldPress) => void;
} {
  const [held, setHeld] = useState<{ readonly drawn: T }>();
  const { drawn } = held ?? { drawn: current };
  const following = useRef<
    { readonly press: (press: HeldPress) => void; readonly stop: () => void } | undefined
  >(undefined);
  const holdThroughPress = (press: HeldPress) => {
    if (following.current !== undefined) {
      following.current.press(press);
      return;
    }
    setHeld({ drawn });
    const pressing = new Map<number, string>();
    let release: number | undefined;
    const letGoIn = (ms: number) => {
      window.clearTimeout(release);
      release = window.setTimeout(() => {
        stop();
        setHeld(undefined);
      }, ms);
    };
    const pressed = ({ pointerId, pointerType }: HeldPress) => {
      window.clearTimeout(release);
      release = undefined;
      pressing.set(pointerId, pointerType);
    };
    const ended = (event: Event) => {
      let clickFollows = false;
      if (event instanceof PointerEvent) {
        const pointerType = pressing.get(event.pointerId);
        if (pointerType === undefined) return;
        pressing.delete(event.pointerId);
        clickFollows = event.type === "pointerup" && pointerType !== "mouse";
      } else {
        pressing.clear();
      }
      if (pressing.size === 0) letGoIn(clickFollows ? LATEST_TAP_CLICK_MS : 0);
    };
    const clicked = () => {
      if (pressing.size === 0) letGoIn(0);
    };
    const over = () => letGoIn(0);
    const stop = () => {
      window.clearTimeout(release);
      for (const end of PRESS_ENDS) window.removeEventListener(end, ended, true);
      window.removeEventListener("click", clicked, true);
      window.removeEventListener("blur", over);
      following.current = undefined;
    };
    for (const end of PRESS_ENDS) window.addEventListener(end, ended, true);
    window.addEventListener("click", clicked, true);
    window.addEventListener("blur", over);
    following.current = { press: pressed, stop };
    pressed(press);
  };
  useEffect(() => () => following.current?.stop(), []);
  return { drawn, held: held !== undefined, holdThroughPress };
}
