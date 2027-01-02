import { type RefObject, useLayoutEffect, useRef, useState } from "react";

function lineEnd(row: HTMLElement): number {
  let end = row.getBoundingClientRect().left;
  for (const child of row.children) {
    const box = child.getBoundingClientRect();
    if (box.width > 0) end = Math.max(end, box.right);
  }
  return end - row.getBoundingClientRect().left;
}

export function useWrapWhenFull(
  ref: RefObject<HTMLElement | null>,
  on: boolean,
  form: string
): boolean {
  const [wraps, setWraps] = useState(false);
  const kept = useRef({ form, needs: 0, wraps: false });
  const read = useRef(() => {});
  useLayoutEffect(() => {
    const row = ref.current;
    const now = kept.current;
    const settle = (next: boolean) => {
      if (now.wraps === next) return;
      now.wraps = next;
      setWraps(next);
    };
    read.current = () => {
      if (!on || row === null) {
        settle(false);
        return;
      }
      const room = row.clientWidth;
      if (room === 0) return;
      if (!now.wraps) {
        const needs = lineEnd(row);
        if (needs <= room + 1) return;
        now.needs = needs;
        settle(true);
      } else if (room >= now.needs) settle(false);
    };
    if (now.form !== form) {
      now.form = form;
      if (now.wraps) {
        settle(false);
        return;
      }
    }
    read.current();
  });
  useLayoutEffect(() => {
    const row = ref.current;
    if (row === null || typeof ResizeObserver === "undefined") return;
    const sizes = new ResizeObserver(() => read.current());
    sizes.observe(row);
    return () => sizes.disconnect();
  }, [ref]);
  return wraps;
}
