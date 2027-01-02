export interface View {
  bottom: number;
  top: number;
}

export function overlaps(rect: Pick<DOMRect, "bottom" | "top">, box: View): boolean {
  return rect.bottom > box.top && rect.top < box.bottom;
}

export interface OwnScrollMark {
  end(): void;
  move(before: number, at: number): void;
  take(at: number): boolean;
}

export function ownScrollMark(): OwnScrollMark {
  let mark: { at: number; frame: number } | null = null;
  const end = (): void => {
    if (mark !== null) window.cancelAnimationFrame(mark.frame);
    mark = null;
  };
  return {
    end,
    move(before, at) {
      if (at === before) return;
      end();
      const frame = window.requestAnimationFrame(() => {
        mark = null;
      });
      mark = { at, frame };
    },
    take(at) {
      const own = mark;
      end();
      return own !== null && own.at === at;
    },
  };
}

export function watchedIn(from: Element, box: Element): Set<Element> {
  const watched = new Set<Element>();
  if (!box.contains(from)) return watched;
  for (let node: Element = from; node !== box; ) {
    const parent: HTMLElement | null = node.parentElement;
    if (parent === null) break;
    for (const beside of parent.children) if (beside !== node) watched.add(beside);
    if (parent !== box) watched.add(parent);
    node = parent;
  }
  return watched;
}

export function rewatch(
  observer: ResizeObserver | null,
  watched: ReadonlySet<Element>,
  now: ReadonlySet<Element>
): void {
  for (const element of watched) if (!now.has(element)) observer?.unobserve(element);
  for (const element of now) if (!watched.has(element)) observer?.observe(element);
}

interface BoxClaim {
  end: () => void;
}

export const claimedBoxes = new Map<Element, BoxClaim>();

export const claimHearers = new Set<(box: Element) => void>();

export function claimBox(box: Element, end: () => void): () => void {
  const claim: BoxClaim = { end };
  claimedBoxes.set(box, claim);
  for (const hear of [...claimHearers]) hear(box);
  return () => {
    if (claimedBoxes.get(box) === claim) claimedBoxes.delete(box);
  };
}
