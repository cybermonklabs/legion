interface HeldFloorOptions {
  readonly watchedElements: (box: HTMLElement) => Set<Element>;
  readonly mutationRoot: (box: HTMLElement) => Node;
  readonly mutationOptions: MutationObserverInit;
  readonly refollow?: (records: MutationRecord[], box: HTMLElement) => boolean;
  readonly shouldRelease: (box: HTMLElement, height: number) => boolean;
}

/** The inline floor the hold replaces, so a release gives the box exactly its own style back. */
interface HeldRange {
  readonly box: HTMLElement;
  readonly priority: string;
  readonly value: string;
  height: number;
}

/** Holds a box's inline minimum height until the caller's geometry makes release safe.
 *  Writing and starting its watches are separate so the floor can precede a DOM commit. */
export class HeldFloor {
  private held: HeldRange | null = null;
  private sizes: ResizeObserver | undefined;
  private mutations: MutationObserver | undefined;
  private watched = new Set<Element>();
  private frame = 0;

  constructor(private readonly options: HeldFloorOptions) {}

  hold(box: HTMLElement, height: number): void {
    if (this.held === null) {
      this.held = {
        box,
        priority: box.style.getPropertyPriority("min-height"),
        value: box.style.getPropertyValue("min-height"),
        height,
      };
    } else {
      this.held.height = height;
    }
    this.held.box.style.setProperty("min-height", `${height}px`);
  }

  watch(): void {
    const held = this.held;
    if (held === null || this.sizes !== undefined) return;
    this.sizes = new ResizeObserver(this.checkNextFrame);
    this.mutations = new MutationObserver((records) => {
      if (this.options.refollow === undefined || this.options.refollow(records, held.box)) {
        this.followContent();
      } else {
        this.checkNextFrame();
      }
    });
    this.mutations.observe(this.options.mutationRoot(held.box), this.options.mutationOptions);
    window.addEventListener("scroll", this.checkNextFrame, { capture: true, passive: true });
    window.addEventListener("resize", this.checkNextFrame);
    this.followContent();
  }

  check(): void {
    const held = this.held;
    if (held !== null && this.options.shouldRelease(held.box, held.height)) this.release();
  }

  release(): void {
    cancelAnimationFrame(this.frame);
    this.frame = 0;
    this.sizes?.disconnect();
    this.sizes = undefined;
    this.mutations?.disconnect();
    this.mutations = undefined;
    this.watched.clear();
    window.removeEventListener("scroll", this.checkNextFrame, { capture: true });
    window.removeEventListener("resize", this.checkNextFrame);
    const held = this.held;
    this.held = null;
    if (held === null) return;
    if (held.value === "") held.box.style.removeProperty("min-height");
    else held.box.style.setProperty("min-height", held.value, held.priority);
  }

  private followContent(): void {
    const held = this.held;
    if (held === null || this.sizes === undefined) return;
    const next = this.options.watchedElements(held.box);
    for (const element of this.watched) if (!next.has(element)) this.sizes.unobserve(element);
    for (const element of next) if (!this.watched.has(element)) this.sizes.observe(element);
    this.watched = next;
    this.checkNextFrame();
  }

  private checkNextFrame = (): void => {
    if (this.held === null || this.frame !== 0) return;
    this.frame = requestAnimationFrame(() => {
      this.frame = 0;
      this.check();
    });
  };
}
