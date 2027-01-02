import { type RefObject, useLayoutEffect, useRef, useState } from "react";
import { armHandOff } from "../lib/arm-hand-off";
import { pressMadeIn } from "../lib/reader-press";
import { CONTROL, NARROW_BELOW } from "./control-names";

const untilMeasured = new WeakMap<Element, () => void>();

export function useNarrowBar(
  ref: RefObject<HTMLElement | null>
): readonly [boolean, RefObject<boolean>, RefObject<() => boolean>] {
  const [narrow, setNarrow] = useState(false);
  const changedByReader = useRef(false);
  const byReader = useRef<() => boolean>(() => false);
  useLayoutEffect(() => {
    const bar = ref.current;
    if (bar === null) return;
    let wasNarrow = false;
    let width = window.innerWidth;
    let height = window.innerHeight;
    let measuring: ResizeObserver | null = null;
    byReader.current = () =>
      pressMadeIn(bar) ||
      measuring !== null ||
      window.innerWidth !== width ||
      window.innerHeight !== height;
    const read = () => {
      const drawn = bar.getBoundingClientRect().width;
      const next = drawn > 0 && drawn < NARROW_BELOW;
      if (next === wasNarrow) return;
      wasNarrow = next;
      changedByReader.current = byReader.current();
      setNarrow(next);
    };
    const measured = () => {
      measuring?.disconnect();
      measuring = null;
    };
    const holdUntilMeasured = () => {
      measured();
      if (typeof ResizeObserver === "undefined") return;
      const watch = new ResizeObserver(() => {
        read();
        if (measuring === watch) measured();
      });
      measuring = watch;
      watch.observe(bar);
    };
    const onResize = () => {
      if (window.innerWidth === width && window.innerHeight === height) return;
      width = window.innerWidth;
      height = window.innerHeight;
      holdUntilMeasured();
    };
    untilMeasured.set(bar, holdUntilMeasured);
    read();
    window.addEventListener("resize", onResize);
    const sizes = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(read);
    sizes?.observe(bar);
    return () => {
      window.removeEventListener("resize", onResize);
      untilMeasured.delete(bar);
      measured();
      sizes?.disconnect();
    };
  }, [ref]);
  return [narrow, changedByReader, byReader];
}

export function armBarFor(focused: Element | null): void {
  const bar = focused?.closest(`[data-control="${CONTROL.controlRow}"]`) ?? null;
  if (focused === null || bar === null) return;
  armHandOff(focused, bar);
  untilMeasured.get(bar)?.();
}
