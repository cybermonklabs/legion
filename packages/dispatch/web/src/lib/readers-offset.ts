export function whereTheReaderIs(scroller: HTMLElement | null): number {
  return scroller === null ? window.scrollY : scroller.scrollTop;
}

let thePageLeftBoxesAt = new WeakMap<HTMLElement, PageLeft>();
let thePageLeftTheWindowAt: PageLeft | undefined;
let pageScrollsRecorded = 0;

interface PageLeft {
  readonly across: number;
  readonly count: number;
  readonly top: number;
}

export function acrossTheBox(scroller: HTMLElement | null): number {
  return scroller === null ? window.scrollX : scroller.scrollLeft;
}

export function resetWhereThePageLeftIt(): void {
  thePageLeftBoxesAt = new WeakMap();
  thePageLeftTheWindowAt = undefined;
}

export function thePageLeftItThere(scroller: HTMLElement | null): boolean {
  return thePageLeftItThereSince(scroller, 0);
}

export function thePageLeftItAtThisTop(scroller: HTMLElement | null): boolean {
  const left = scroller === null ? thePageLeftTheWindowAt : thePageLeftBoxesAt.get(scroller);
  return left !== undefined && left.top === whereTheReaderIs(scroller);
}

export function thePagesOwnScrollCount(): number {
  return pageScrollsRecorded;
}

export function thePageLeftItThereSince(scroller: HTMLElement | null, mark: number): boolean {
  const left = scroller === null ? thePageLeftTheWindowAt : thePageLeftBoxesAt.get(scroller);
  return (
    left !== undefined &&
    left.count > mark &&
    left.top === whereTheReaderIs(scroller) &&
    left.across === acrossTheBox(scroller)
  );
}

export function whereThePageLeftIt(scroller: HTMLElement): number | undefined {
  return thePageLeftBoxesAt.get(scroller)?.top;
}

const pageScrollReaders = new Set<(scroller: HTMLElement | null) => void>();

export function watchPageScroll(read: (scroller: HTMLElement | null) => void): () => void {
  pageScrollReaders.add(read);
  return () => {
    pageScrollReaders.delete(read);
  };
}

export function thePageWillScroll(scroller: HTMLElement | null): void {
  for (const read of pageScrollReaders) read(scroller);
}

export function thePageLeftIt(scroller: HTMLElement | null): void {
  pageScrollsRecorded += 1;
  const left: PageLeft = {
    across: acrossTheBox(scroller),
    count: pageScrollsRecorded,
    top: whereTheReaderIs(scroller),
  };
  if (scroller === null) {
    thePageLeftTheWindowAt = left;
  } else {
    thePageLeftBoxesAt.set(scroller, left);
  }
  for (const read of pageScrollReaders) read(scroller);
}
