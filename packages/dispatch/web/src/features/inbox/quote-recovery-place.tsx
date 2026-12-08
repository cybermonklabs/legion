import { Component, type ReactNode } from "react";

interface QuoteRecoveryPlaceProps {
  readonly children: ReactNode;
  readonly pending: boolean;
  readonly quiet: () => boolean;
  readonly region: HTMLElement | null;
}

/** Holds only the recovering ask's existing turn list through a quiet quote's draw and intake.
 *  Like ViewportAnchor's holdNativeAnchoring, the hold starts before DOM mutations, reads its
 *  style back, and ends two rendering frames after intake. It never moves a scroll offset or
 *  changes the document's anchoring policy. See components/focus-place.ts's module doc. */
export class QuoteRecoveryPlace extends Component<QuoteRecoveryPlaceProps, object, null> {
  private releaseHold: (() => void) | undefined;
  private releaseFrame: number | undefined;

  getSnapshotBeforeUpdate(): null {
    const { pending, quiet, region } = this.props;
    if (pending && quiet() && region !== null && this.releaseHold === undefined) {
      this.releaseHold = holdAnchoring(region);
    }
    return null;
  }

  componentDidUpdate(): void {
    if (!this.props.pending) this.quoteTaken();
  }

  componentWillUnmount(): void {
    this.release();
  }

  /** Intake has committed the quote's text, including when its focus permission expired. */
  quoteTaken(): void {
    if (this.releaseHold === undefined) return;
    if (this.releaseFrame !== undefined) cancelAnimationFrame(this.releaseFrame);
    this.releaseFrame = requestAnimationFrame(() => {
      this.releaseFrame = requestAnimationFrame(() => this.release());
    });
  }

  private release(): void {
    if (this.releaseFrame !== undefined) cancelAnimationFrame(this.releaseFrame);
    this.releaseFrame = undefined;
    const release = this.releaseHold;
    this.releaseHold = undefined;
    release?.();
  }

  render(): ReactNode {
    return this.props.children;
  }
}

// Two asks can recover in the same list before either intake has finished. The last hold restores
// the style the list had before the first, not the intermediate hold's `none`.
const holds = new WeakMap<
  HTMLElement,
  { count: number; readonly priority: string; readonly value: string }
>();

function holdAnchoring(region: HTMLElement): () => void {
  let held = holds.get(region);
  if (held === undefined) {
    held = {
      count: 0,
      priority: region.style.getPropertyPriority("overflow-anchor"),
      value: region.style.getPropertyValue("overflow-anchor"),
    };
    holds.set(region, held);
    region.style.setProperty("overflow-anchor", "none");
    void getComputedStyle(region).overflowAnchor;
  }
  held.count += 1;
  const holding = held;
  return () => {
    holding.count -= 1;
    if (holding.count !== 0) return;
    holds.delete(region);
    if (holding.value === "") region.style.removeProperty("overflow-anchor");
    else region.style.setProperty("overflow-anchor", holding.value, holding.priority);
  };
}
