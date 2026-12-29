interface HeldStyle {
  count: number;
  readonly priority: string;
  readonly value: string;
}

const holds = new WeakMap<HTMLElement, HeldStyle>();

export class AnchoringHold {
  private boxes: readonly HTMLElement[] = [];
  private releaseFrame: number | undefined;

  get held(): boolean {
    return this.boxes.length !== 0;
  }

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
