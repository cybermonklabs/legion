interface HeldStyle {
  count: number;
  readonly priority: string;
  readonly value: string;
}

// Overlapping holds restore the first holder's inline style only after the last owner releases.
const holds = new WeakMap<HTMLElement, HeldStyle>();

/** Turns a box's native scroll anchoring off before a DOM change, until this owner releases it.
 *  Owners share the saved inline style, but each cancels and renews its own release frames. */
export class AnchoringHold {
  private boxes: readonly HTMLElement[] = [];
  private releaseFrame: number | undefined;

  get held(): boolean {
    return this.boxes.length !== 0;
  }

  /** Holds these boxes, replacing any others this owner held. A repeated hold reasserts and reads
   *  the style back before returning, without counting this owner again or saving `none`. */
  hold(...boxes: HTMLElement[]): void {
    this.cancelRelease();
    if (
      this.boxes.length !== boxes.length ||
      this.boxes.some((box, index) => box !== boxes[index])
    ) {
      this.release();
      this.boxes = boxes;
      for (const box of boxes) {
        let held = holds.get(box);
        if (held === undefined) {
          held = {
            count: 0,
            priority: box.style.getPropertyPriority("overflow-anchor"),
            value: box.style.getPropertyValue("overflow-anchor"),
          };
          holds.set(box, held);
        }
        held.count += 1;
      }
    }
    for (const box of boxes) box.style.setProperty("overflow-anchor", "none");
    for (const box of boxes) void getComputedStyle(box).overflowAnchor;
  }

  /** Releases after a rendering update has run with anchoring off: two frames on, since a frame's
   *  callbacks run before its layout. WebKit can adjust for a commit's shift at a later layout.
   *  Asking again replaces the queued release, starting those two frames again. */
  releaseAfterRendering(): void {
    if (!this.held) return;
    this.cancelRelease();
    this.releaseFrame = requestAnimationFrame(() => {
      this.releaseFrame = requestAnimationFrame(() => {
        this.releaseFrame = undefined;
        this.release();
      });
    });
  }

  /** Releases this owner's boxes at once, restoring each box only once its last owner releases. */
  release(): void {
    this.cancelRelease();
    const boxes = this.boxes;
    this.boxes = [];
    for (const box of boxes) {
      const held = holds.get(box);
      if (held === undefined) continue;
      held.count -= 1;
      if (held.count !== 0) continue;
      holds.delete(box);
      if (held.value === "") box.style.removeProperty("overflow-anchor");
      else box.style.setProperty("overflow-anchor", held.value, held.priority);
    }
  }

  private cancelRelease(): void {
    if (this.releaseFrame === undefined) return;
    cancelAnimationFrame(this.releaseFrame);
    this.releaseFrame = undefined;
  }
}
