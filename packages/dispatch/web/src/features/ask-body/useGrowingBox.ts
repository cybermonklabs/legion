import { useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { putTheBoxAt, whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { drawnHeight } from "./block-question";

const EASE_MS = 160;
const LONGEST_EASE_MS = 1_600;
const EASE_MS_PER_PX = 4;
const SHRINK_WAIT_MS = 150;

function stillness(): boolean {
  return window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true;
}

function easeMs(from: number, to: number): number {
  return Math.min(LONGEST_EASE_MS, Math.max(EASE_MS, Math.abs(to - from) * EASE_MS_PER_PX));
}

function easeTo(box: HTMLElement, height: number): void {
  if (stillness()) {
    box.style.removeProperty("transition");
  } else {
    box.style.transition = `height ${easeMs(box.getBoundingClientRect().height, height)}ms ease-out`;
  }
  box.style.height = `${height}px`;
}

function free(box: HTMLElement): void {
  box.style.removeProperty("height");
  box.style.removeProperty("overflow");
  box.style.removeProperty("transition");
}

function naturalHeight(box: HTMLElement): number {
  const child = box.firstElementChild;
  if (child === null) return 0;
  const inside = window.getComputedStyle(child);
  const around = window.getComputedStyle(box);
  const edges = [
    inside.marginTop,
    inside.marginBottom,
    around.paddingTop,
    around.paddingBottom,
    around.borderTopWidth,
    around.borderBottomWidth,
  ];
  return edges.reduce(
    (height, edge) => height + (Number.parseFloat(edge) || 0),
    child.getBoundingClientRect().height
  );
}

function freezeHeight(box: HTMLElement): void {
  const height = box.getBoundingClientRect().height;
  box.style.removeProperty("transition");
  box.style.height = `${height}px`;
  box.style.overflow = naturalHeight(box) > height ? "auto" : "";
}

export function useGrowingBox(
  growing: boolean,
  filled: boolean,
  freezeOnReduce = false
): (element: HTMLElement | null) => void {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const floor = useRef(0);
  const frozen = useRef(false);
  useLayoutEffect(() => {
    if (box === null) return undefined;
    const inner = box.firstElementChild;
    const innerHeight = (): number => inner?.getBoundingClientRect().height ?? 0;
    if (!growing) {
      if (box.style.height !== "" && innerHeight() === 0) {
        frozen.current = false;
        free(box);
      }
      return undefined;
    }
    floor.current = box.getBoundingClientRect().height;
    box.style.overflow = "clip";
    const follow = (): void => {
      if (frozen.current) {
        box.style.overflow = naturalHeight(box) > box.getBoundingClientRect().height ? "auto" : "";
        return;
      }
      const height = innerHeight();
      if (height === 0) {
        box.style.removeProperty("height");
      } else {
        floor.current = Math.max(floor.current, height);
        easeTo(box, floor.current);
      }
    };
    follow();
    const watch = new ResizeObserver(follow);
    if (inner !== null) watch.observe(inner);
    const motion = window.matchMedia?.("(prefers-reduced-motion: reduce)");
    const stopMoving = (): void => {
      if (freezeOnReduce) {
        frozen.current = stillness();
        if (frozen.current) freezeHeight(box);
        else follow();
      } else if (stillness()) {
        box.style.removeProperty("transition");
        box.style.height = `${Math.max(floor.current, innerHeight())}px`;
      }
    };
    motion?.addEventListener("change", stopMoving);
    return () => {
      motion?.removeEventListener("change", stopMoving);
      watch.disconnect();
    };
  }, [box, freezeOnReduce, growing]);
  useLayoutEffect(() => {
    if (box === null) return undefined;
    if (growing) {
      if (filled && box.style.height === "") box.style.height = `${floor.current}px`;
      return undefined;
    }
    if (box.style.height === "") return undefined;
    if (stillness() && !frozen.current) {
      free(box);
      return undefined;
    }
    const fits = (): void => {
      if (Math.abs(naturalHeight(box) - box.getBoundingClientRect().height) <= 1) {
        box.style.removeProperty("overflow");
      } else {
        box.style.overflow = "clip";
      }
    };
    box.style.overflow = "clip";
    let pending = 0;
    const ease = (settled = false): void => {
      const to = naturalHeight(box);
      const from = box.getBoundingClientRect().height;
      if (frozen.current) {
        box.style.overflow = to > from ? "auto" : "";
        return;
      }
      if (to <= 0 || Math.abs(to - from) <= 0.5) {
        fits();
        return;
      }
      box.style.overflow = "clip";
      if (to < from && !settled) {
        window.clearTimeout(pending);
        pending = window.setTimeout(() => ease(true), SHRINK_WAIT_MS);
        return;
      }
      window.clearTimeout(pending);
      box.style.transition = "none";
      box.style.height = `${from}px`;
      box.getBoundingClientRect();
      easeTo(box, to);
      if (stillness()) fits();
    };
    box.addEventListener("transitionend", fits);
    const watch = new ResizeObserver(() => ease());
    const follow = (): void => {
      watch.disconnect();
      const child = box.firstElementChild;
      if (child !== null) watch.observe(child);
      ease();
    };
    const drawn = new MutationObserver(follow);
    drawn.observe(box, { childList: true, subtree: true });
    follow();
    const motion = window.matchMedia?.("(prefers-reduced-motion: reduce)");
    const stopMoving = (): void => {
      window.clearTimeout(pending);
      if (freezeOnReduce) {
        frozen.current = stillness();
        if (frozen.current) freezeHeight(box);
        else ease(true);
      } else if (stillness()) {
        box.style.removeProperty("transition");
        const height = naturalHeight(box);
        if (height > 0) box.style.height = `${height}px`;
        fits();
      }
    };
    motion?.addEventListener("change", stopMoving);
    return () => {
      window.clearTimeout(pending);
      box.removeEventListener("transitionend", fits);
      motion?.removeEventListener("change", stopMoving);
      drawn.disconnect();
      watch.disconnect();
    };
  }, [box, freezeOnReduce, growing, filled]);
  return setBox;
}

const REDUCED_MOTION = "(prefers-reduced-motion: reduce)";
const HEIGHT_TOLERANCE_PX = 0.5;
const STEP_PX = 8;

function reserveEditor(editor: Element, height: number, overflow: "auto" | "clip") {
  const last = editor.querySelector(":scope > p:last-of-type");
  const trailing = last ? Number.parseFloat(getComputedStyle(last).marginBottom) || 0 : 0;
  const margin = Number.parseFloat(getComputedStyle(editor).marginBottom) || 0;
  return editor.animate?.(
    { height: `${height}px`, marginBottom: `${margin + trailing}px`, overflow },
    { duration: 0, fill: "forwards" }
  );
}

function keepEditorHeight(editor: HTMLElement, height: number): () => void {
  let held = reserveEditor(editor, height, "auto");
  let frame = 0;
  const motion = window.matchMedia(REDUCED_MOTION);
  const release = () => {
    cancelAnimationFrame(frame);
    motion.removeEventListener("change", change);
    away.disconnect();
    held?.cancel();
  };
  const fit = () => {
    if (!editor.isConnected) {
      release();
      return;
    }
    const scroll = editor.scrollTop;
    const before = editor.getBoundingClientRect();
    const target = drawnHeight(editor, before.width) + scroll;
    if (target > 0 && Math.abs(height - target) > STEP_PX) {
      height += Math.sign(target - height) * STEP_PX;
      held?.cancel();
      held = reserveEditor(editor, height, "auto");
      editor.scrollTop = scroll;
      frame = requestAnimationFrame(fit);
    } else if (scroll > STEP_PX) {
      editor.scrollTop = scroll - STEP_PX;
      frame = requestAnimationFrame(fit);
    } else {
      release();
    }
    if (scroll > 0) {
      const pane = whatScrolls(editor);
      const shift = editor.getBoundingClientRect().top - before.top + scroll - editor.scrollTop;
      putTheBoxAt(pane, whereTheReaderIs(pane) + shift);
    }
  };
  const change = () => {
    cancelAnimationFrame(frame);
    if (!motion.matches) frame = requestAnimationFrame(fit);
  };
  const away = new IntersectionObserver(([entry]) => {
    if (entry && !entry.isIntersecting) release();
  });
  away.observe(editor.parentElement ?? editor);
  motion.addEventListener("change", change);
  return release;
}

export function useBlockQuestionBox({
  editor,
  growing,
  handBack,
  root,
  ready,
  run,
  showing,
}: {
  editor: HTMLElement | null;
  growing: boolean;
  handBack: () => void;
  root: HTMLElement | null;
  ready: boolean;
  run: string;
  showing: boolean;
}): (element: HTMLElement | null) => void {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const drawing = useRef<{ run: string; floor: number; frozen?: number }>(undefined);
  const reservation = useRef<(() => void) | undefined>(undefined);
  const release = useRef(handBack);
  release.current = handBack;
  useLayoutEffect(
    () => () => {
      reservation.current?.();
      reservation.current = undefined;
    },
    [box, editor, run]
  );
  useLayoutEffect(() => {
    if (box === null || editor === null) return undefined;
    const motion = window.matchMedia(REDUCED_MOTION);
    if (!showing) {
      free(box);
      drawing.current = undefined;
      if (!growing) return undefined;
      const floor = editor.getBoundingClientRect().height;
      if (floor <= 0) return undefined;
      drawing.current = { run, floor };
      const hold = reserveEditor(editor, floor, "clip");
      return () => hold?.cancel();
    }

    const rect = box.getBoundingClientRect();
    const current: NonNullable<typeof drawing.current> =
      drawing.current?.run === run
        ? drawing.current
        : { run, floor: drawnHeight(editor, rect.width) };
    drawing.current = current;
    const first = box.style.height === "";
    if (first && current.floor > 0) box.style.height = `${current.floor}px`;
    box.style.overflow = "clip";
    let frame = 0;
    let animation = 0;
    let target: number | undefined;
    let previousStep = 0;
    let matched = false;
    const aim = (to: number) => {
      if (target === to) return;
      const limit = animation && previousStep > 0 ? Math.min(STEP_PX, previousStep + 0.5) : STEP_PX;
      cancelAnimationFrame(animation);
      animation = 0;
      target = to;
      const from = box.getBoundingClientRect().height;
      if (motion.matches || Math.abs(to - from) <= HEIGHT_TOLERANCE_PX) {
        box.style.height = `${to}px`;
        return;
      }
      const count = Math.max(10, Math.ceil((2 * Math.abs(to - from)) / limit));
      let step = 0;
      let height = from;
      const move = () => {
        animation = 0;
        if (motion.matches) return;
        step += 1;
        const next = to + (from - to) * (1 - step / count) ** 2;
        previousStep = Math.abs(next - height);
        height = next;
        box.style.height = `${next}px`;
        if (step < count) animation = requestAnimationFrame(move);
      };
      animation = requestAnimationFrame(move);
    };
    const follow = () => {
      const height = naturalHeight(box);
      if (height <= 0) return;
      if (current.frozen !== undefined) {
        box.style.overflow = height > current.frozen ? "auto" : "clip";
      } else {
        current.floor = Math.max(current.floor, height);
        aim(current.floor);
      }
    };
    const land = () => {
      if (!box.isConnected || !editor.isConnected) return;
      const height = drawnHeight(editor, box.getBoundingClientRect().width);
      if (height > 0) {
        if (motion.matches) {
          if (
            current.frozen !== undefined &&
            Math.abs(current.frozen - height) > HEIGHT_TOLERANCE_PX
          ) {
            reservation.current = keepEditorHeight(editor, current.frozen);
          }
          free(box);
          flushSync(() => release.current());
          return;
        }
        aim(height);
        const options = root?.querySelector("fieldset:has([data-ask-option])")?.parentElement;
        const fits =
          !animation &&
          Math.abs(box.getBoundingClientRect().height - height) <= HEIGHT_TOLERANCE_PX &&
          (!options || Math.abs(options.getBoundingClientRect().height - naturalHeight(options)) <= 1);
        if (matched && fits) {
          free(box);
          flushSync(() => release.current());
          return;
        }
        matched = fits;
      }
      frame = requestAnimationFrame(land);
    };
    const following = growing;
    let painted = !first;
    const watch = following
      ? new ResizeObserver(() => {
          if (painted) follow();
        })
      : undefined;
    if (watch && box.firstElementChild) watch.observe(box.firstElementChild);
    if (following) {
      frame = requestAnimationFrame(() => {
        frame = requestAnimationFrame(() => {
          painted = true;
          follow();
        });
      });
    } else if (ready) {
      frame = requestAnimationFrame(land);
    }
    const change = () => {
      if (motion.matches) {
        cancelAnimationFrame(animation);
        animation = 0;
        const height = box.getBoundingClientRect().height;
        current.frozen = height;
        target = undefined;
        box.style.height = `${height}px`;
        box.style.overflow = naturalHeight(box) > height ? "auto" : "clip";
      } else if (current.frozen !== undefined) {
        current.floor = current.frozen;
        current.frozen = undefined;
      }
      if (following) follow();
    };
    motion.addEventListener("change", change);
    return () => {
      cancelAnimationFrame(frame);
      cancelAnimationFrame(animation);
      watch?.disconnect();
      motion.removeEventListener("change", change);
    };
  }, [box, editor, growing, ready, root, run, showing]);
  return setBox;
}
