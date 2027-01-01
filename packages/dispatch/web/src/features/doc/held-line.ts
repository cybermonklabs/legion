import { moveTheBox } from "./readers-place";

const PROBE_STEP_PX = 8;

function drawnAt(element: HTMLElement, within: string, x: number, y: number): Element | undefined {
  const hit = document.elementFromPoint(x, y);
  if (hit !== null && element.contains(hit)) return hit;
  return [...element.querySelectorAll(within)].find((part) => {
    const { bottom, top } = part.getBoundingClientRect();
    return top <= y && y < bottom;
  });
}

export function probeDown<T>(
  element: HTMLElement,
  within: string,
  rect: DOMRect,
  from: number,
  to: number,
  found: (at: Element, y: number) => T | null
): T | null {
  const x = rect.left + rect.width / 2;
  for (let offset = from; offset <= to; offset += PROBE_STEP_PX) {
    const y = rect.top + offset;
    const at = drawnAt(element, within, x, y);
    const answer = at === undefined ? null : found(at, y);
    if (answer !== null) return answer;
  }
  return null;
}

export type HeldLine = readonly { readonly element: Element; readonly top: number }[];

export function lineThrough(element: HTMLElement, within: string, under: Element): HeldLine | null {
  const part = under.closest(within);
  if (part === null || !element.contains(part)) return null;
  const line: Element[] = [];
  for (let at: Element | null = under; at !== null; at = at.parentElement) {
    line.push(at);
    if (at === part) break;
  }
  return measuredLine(element, line);
}

function measuredLine(element: HTMLElement, line: readonly Element[]): HeldLine {
  const edge = element.getBoundingClientRect().top;
  return line
    .filter((on) => on.isConnected && element.contains(on))
    .map((on) => ({ element: on, top: on.getBoundingClientRect().top - edge }));
}

function blockAcross(under: Element, y: number): Element | null {
  let block = under;
  for (;;) {
    if ([...block.childNodes].some((node) => node instanceof Text && node.data.trim() !== "")) {
      return block;
    }
    const drawn = [...block.children]
      .map((child) => ({ box: child.getBoundingClientRect(), child }))
      .filter(({ box }) => box.height > 0);
    const across = drawn.find(({ box }) => box.top <= y && y < box.bottom);
    if (across === undefined) return drawn.some(({ box }) => box.bottom <= y) ? null : block;
    block = across.child;
  }
}

export function lineInTheMiddle(element: HTMLElement, within: string): HeldLine | null {
  const rect = element.getBoundingClientRect();
  let between: HeldLine | null = null;
  const line = probeDown(element, within, rect, rect.height / 2, rect.height * 0.75, (at, y) => {
    if (lineThrough(element, within, at) === null) return null;
    const block = blockAcross(at, y);
    if (block !== null) return lineThrough(element, within, block);
    between ??= lineThrough(element, within, at);
    return null;
  });
  return line ?? between;
}

function offsetOf(element: HTMLElement, kept: HeldLine[number]): number {
  return kept.element.getBoundingClientRect().top - element.getBoundingClientRect().top - kept.top;
}

export function holdTheLine(
  element: HTMLElement,
  held: HeldLine,
  kept: HeldLine[number]
): HeldLine {
  moveTheBox(element, offsetOf(element, kept));
  const short = offsetOf(element, kept);
  return measuredLine(
    element,
    held.map(({ element: on }) => on)
  ).map(({ element: on, top }) => ({ element: on, top: top - short }));
}
