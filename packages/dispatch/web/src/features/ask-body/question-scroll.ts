import { putTheBoxAt, whatScrolls } from "../doc/readers-place";
import { AnchoringHold } from "../shell/native-anchoring";

interface QuestionPosition {
  readonly box: HTMLElement;
  readonly top: number;
  readonly page: boolean;
}

export class QuestionScroll {
  private readonly anchoring = new AnchoringHold();
  private position: QuestionPosition | undefined;
  private tail: { box: HTMLElement; node: HTMLElement } | undefined;

  capture(question: HTMLElement): void {
    const pane = whatScrolls(question);
    const box = pane ?? document.scrollingElement;
    if (!(box instanceof HTMLElement)) return;
    if (this.tail !== undefined && this.tail.box !== box) this.removeTail();
    this.position = { box, top: box.scrollTop, page: pane === null };
    this.anchoring.hold(box);
  }

  restore(): void {
    const position = this.position;
    if (position === undefined) return;
    this.position = undefined;
    const { box, top, page } = position;
    const missing = Math.ceil(top + box.clientHeight - box.scrollHeight);
    if (missing > 0) {
      const node = this.tail?.node ?? this.addTail(box, page);
      node.style.height = `${node.offsetHeight + missing}px`;
    }
    putTheBoxAt(page ? null : box, top);
    this.anchoring.releaseAfterRendering();
  }

  release(): void {
    this.position = undefined;
    this.anchoring.release();
    this.removeTail();
  }

  private addTail(box: HTMLElement, page: boolean): HTMLElement {
    // Leave the previous offset reachable when a shorter question reduces scroll height.
    const node = document.createElement("div");
    node.setAttribute("aria-hidden", "true");
    node.style.flex = "none";
    node.style.width = "0";
    node.style.pointerEvents = "none";
    node.style.overflowAnchor = "none";
    (page ? document.body : box).append(node);
    this.tail = { box, node };
    window.addEventListener("scroll", this.trim, { capture: true, passive: true });
    return node;
  }

  private readonly trim = (): void => {
    const tail = this.tail;
    if (
      tail !== undefined &&
      tail.box.scrollHeight - tail.box.clientHeight - tail.box.scrollTop >= tail.node.offsetHeight
    ) {
      this.removeTail();
    }
  };

  private removeTail(): void {
    this.tail?.node.remove();
    this.tail = undefined;
    window.removeEventListener("scroll", this.trim, true);
  }
}
