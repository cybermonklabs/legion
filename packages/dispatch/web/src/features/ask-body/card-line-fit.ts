import { createRef, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

interface CardLineParts {
  readonly asked: RefObject<HTMLSpanElement | null>;
  readonly dot: RefObject<HTMLSpanElement | null>;
  readonly end: RefObject<HTMLDivElement | null>;
  readonly gap: RefObject<HTMLSpanElement | null>;
  readonly kind: RefObject<HTMLSpanElement | null>;
  readonly label: RefObject<HTMLSpanElement | null>;
  readonly line: RefObject<HTMLSpanElement | null>;
  readonly room: RefObject<HTMLSpanElement | null>;
  readonly sizes: RefObject<HTMLSpanElement | null>;
  readonly strip: RefObject<HTMLSpanElement | null>;
}

interface CardLineChoice {
  readonly split: boolean;
  readonly stacked: boolean;
}

const AS_DRAWN: CardLineChoice = { split: false, stacked: false };

const ROUNDING = 1 / 128;

const LEAST: Readonly<Record<string, string>> = { flex: "none", width: "min-content" };
const WHOLE: Readonly<Record<string, string>> = { flex: "none", width: "max-content" };

const REFIT_BUDGET_MS = 8;
// Each queued refit, with the header's box that says whether it is near the screen.
const pendingRefits = new Map<() => void, Element>();
let refitFrame: number | undefined;
let refitBudgetEnd: number | undefined;

function refitBudget(): number {
  if (refitBudgetEnd === undefined) {
    refitBudgetEnd = performance.now() + REFIT_BUDGET_MS;
    setTimeout(() => {
      refitBudgetEnd = undefined;
    }, 0);
  }
  return refitBudgetEnd;
}

function requestRefitFrame(): void {
  if (refitFrame !== undefined || pendingRefits.size === 0) return;
  refitFrame = window.requestAnimationFrame(() => {
    refitFrame = undefined;
    const stopAt = refitBudget();
    // A header can come near the screen after it was queued, with no resize to tell it. So each
    // frame judges the queue again, before it writes anything: the headers near the screen refit
    // whatever the budget, and the budget limits only the headers still far off it.
    const near = [...pendingRefits].filter(([, box]) => nearScreen(box));
    for (const [refit] of near) {
      pendingRefits.delete(refit);
      flushSync(refit);
    }
    let refitted = near.length > 0;
    for (const refit of pendingRefits.keys()) {
      if (refitted && performance.now() >= stopAt) break;
      pendingRefits.delete(refit);
      flushSync(refit);
      refitted = true;
    }
    requestRefitFrame();
  });
}

function refitNow(refit: () => void): void {
  refitBudget();
  pendingRefits.delete(refit);
  flushSync(refit);
}

function refitInBudget(refit: () => void, box: Element): void {
  if (pendingRefits.size === 0 && performance.now() < refitBudget()) {
    flushSync(refit);
    return;
  }
  pendingRefits.set(refit, box);
  requestRefitFrame();
}

function nearScreen(element: Element): boolean {
  const box = element.getBoundingClientRect();
  return box.bottom > -window.innerHeight && box.top < 2 * window.innerHeight;
}

function px(length: string): number {
  return Number.parseFloat(length) || 0;
}

function withStyles<T>(
  writes: readonly (readonly [HTMLElement, Readonly<Record<string, string>>])[],
  read: () => T
): T {
  const kept = writes.map(([element]) => element.getAttribute("style"));
  try {
    for (const [element, style] of writes) {
      for (const [property, value] of Object.entries(style)) {
        element.style.setProperty(property, value);
      }
    }
    return read();
  } finally {
    for (const [index, [element]] of writes.entries()) {
      const style = kept[index];
      if (style === null || style === undefined) element.removeAttribute("style");
      else element.setAttribute("style", style);
    }
  }
}

function lineChoice(
  parts: CardLineParts,
  led: boolean,
  whole: boolean
): CardLineChoice | undefined {
  const asked = parts.asked.current;
  const end = parts.end.current;
  const line = parts.line.current;
  const strip = parts.strip.current;
  if (asked === null || end === null || line === null || strip === null) return AS_DRAWN;
  if (asked.getBoundingClientRect().width === 0) return undefined;
  const named = line.firstElementChild;
  const time = line.querySelector("time");
  if (!(named instanceof HTMLElement) || time === null || named.contains(time)) return AS_DRAWN;
  const width = strip.getBoundingClientRect().width;
  const gap = parts.gap.current;
  const wide = gap !== null && gap.getClientRects().length > 0;
  const badges = parts.sizes.current?.getBoundingClientRect().width ?? 0;
  const kind = led ? parts.kind.current : null;
  const label = parts.label.current;
  const dot = parts.dot.current;
  const room = parts.room.current;
  const writes: [HTMLElement, Readonly<Record<string, string>>][] = [
    [named, LEAST],
    [time, WHOLE],
  ];
  if (kind !== null) writes.push([kind, WHOLE]);
  if (label !== null) writes.push([label, WHOLE]);
  if (dot !== null) writes.push([dot, { display: "contents" }]);
  const [least, when, widest, labelWidth] = withStyles(
    writes,
    (): [number, number, number, number] => [
      named.getBoundingClientRect().width,
      time.getBoundingClientRect().width,
      kind?.getBoundingClientRect().width ?? 0,
      label?.getBoundingClientRect().width ?? 0,
    ]
  );
  const most = whole
    ? withStyles([[named, WHOLE]], () => named.getBoundingClientRect().width)
    : least;
  const after = px(getComputedStyle(line).columnGap) + when + badges;
  const beside = led
    ? widest +
      (kind === null || gap === null ? 0 : px(getComputedStyle(gap).marginRight)) +
      (room === null ? 0 : labelWidth + px(getComputedStyle(room).marginLeft))
    : label === null
      ? 0
      : labelWidth + px(getComputedStyle(end).columnGap);
  const stacked = wide && least + after + beside - width > ROUNDING;
  const across = wide && !stacked ? width - beside : width;
  return { split: most + after - across > ROUNDING, stacked };
}

interface CardLineFit extends CardLineChoice {
  readonly parts: CardLineParts;
}

export function useCardLineFit({
  badged,
  led,
  whole,
}: {
  badged: boolean;
  led: boolean;
  whole: boolean;
}): CardLineFit {
  const [parts] = useState<CardLineParts>(() => ({
    asked: createRef<HTMLSpanElement>(),
    dot: createRef<HTMLSpanElement>(),
    end: createRef<HTMLDivElement>(),
    gap: createRef<HTMLSpanElement>(),
    kind: createRef<HTMLSpanElement>(),
    label: createRef<HTMLSpanElement>(),
    line: createRef<HTMLSpanElement>(),
    room: createRef<HTMLSpanElement>(),
    sizes: createRef<HTMLSpanElement>(),
    strip: createRef<HTMLSpanElement>(),
  }));
  const [choice, setChoice] = useState(AS_DRAWN);
  const chosen = useRef(AS_DRAWN);
  useLayoutEffect(() => {
    const end = parts.end.current;
    const strip = parts.strip.current;
    if (
      !badged ||
      end === null ||
      strip === null ||
      getComputedStyle(strip).position !== "absolute"
    ) {
      if (chosen.current.split || chosen.current.stacked) {
        chosen.current = AS_DRAWN;
        setChoice(AS_DRAWN);
      }
      return;
    }
    const choose = () => {
      const next = lineChoice(parts, led, whole);
      if (
        next === undefined ||
        (next.split === chosen.current.split && next.stacked === chosen.current.stacked)
      ) {
        return;
      }
      chosen.current = next;
      setChoice(next);
    };
    const refit = () => (nearScreen(end) ? refitNow(choose) : refitInBudget(choose, end));
    const sizes = new ResizeObserver(refit);
    let watched: readonly Element[] = [];
    const watchSizes = () => {
      const label = parts.label.current;
      const boxes = [
        strip,
        parts.sizes.current,
        label?.querySelector("[data-ask-state-label]"),
        label?.querySelector("[data-copy-ref] button"),
      ].filter((box): box is Element => box !== null && box !== undefined);
      if (boxes.length === watched.length && boxes.every((box, at) => box === watched[at])) return;
      sizes.disconnect();
      for (const box of boxes) sizes.observe(box);
      watched = boxes;
    };
    watchSizes();
    const contents = new MutationObserver((records) => {
      watchSizes();
      if (
        records.some(({ target }) => {
          const element = target instanceof Element ? target : target.parentElement;
          return element?.closest("[data-copy-ref]") != null;
        })
      ) {
        refitNow(choose);
      } else {
        refit();
      }
    });
    contents.observe(end, { characterData: true, childList: true, subtree: true });
    const touchFloor = window.matchMedia("(width < 80rem) and (any-pointer: coarse)");
    touchFloor.addEventListener("change", refit);
    document.fonts.addEventListener("loadingdone", refit);
    choose();
    return () => {
      pendingRefits.delete(choose);
      sizes.disconnect();
      contents.disconnect();
      touchFloor.removeEventListener("change", refit);
      document.fonts.removeEventListener("loadingdone", refit);
    };
  }, [badged, led, parts, whole]);
  return { parts, split: choice.split, stacked: choice.stacked };
}
