import {
  Component,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useMemo,
  useRef,
} from "react";

import { causedByReader, focusLost } from "../../components/focus-place";
import { READER_ACTS } from "../../components/reader-acts";
import { watchFocusLeaving } from "../shell/roving";
import { onQuote } from "../threads/quote-reply";

/** Quote's pending landing accepts only acts that continue its Retry, without renewing it.
 *  See the module doc of `components/focus-place.ts`. */
export function useQuoteLanding() {
  const pending = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => pending.current?.abort(), []);
  return useMemo(
    () => ({
      grant: (destination: (into: Node) => boolean, continues: (event: Event) => boolean) => {
        pending.current?.abort();
        const source = document.activeElement;
        const landing = new AbortController();
        for (const type of READER_ACTS) {
          window.addEventListener(
            type,
            (event) => {
              if (continues(event) === true) return;
              landing.abort();
            },
            { capture: true, signal: landing.signal }
          );
        }
        pending.current = landing;
        const stop = watchFocusLeaving(
          (into) => into === source || destination(into),
          () => landing.abort()
        );
        landing.signal.addEventListener("abort", stop, { once: true });
        return landing.signal;
      },
      take: () => {
        const open = pending.current;
        if (open === undefined || open.signal.aborted) return false;
        open.abort();
        return true;
      },
    }),
    []
  );
}

interface PendingQuote {
  readonly quiet: () => boolean;
  readonly region: HTMLElement | null;
  readonly retried: () => void;
  readonly take: () => boolean;
}

/** A quote's words wait independently of its landing, including through its thread's retry.
 *  See the module doc of `components/focus-place.ts`. */
export function useQuoteRecovery({
  quoteName,
  retry,
  toggle,
  openComposer,
}: {
  readonly quoteName: string | undefined;
  readonly retry: RefObject<HTMLButtonElement | null>;
  readonly toggle: RefObject<HTMLButtonElement | null>;
  readonly openComposer: () => void;
}) {
  const quoteFocus = useQuoteLanding();
  const pendingQuote = useRef<PendingQuote | undefined>(undefined);
  const recoveryPlace = useRef<QuoteRecoveryPlace>(null);
  const quietQuote = useCallback(() => pendingQuote.current?.quiet() ?? false, []);
  const takeQuoteFocus = useCallback(() => {
    const allowed = pendingQuote.current?.take() ?? false;
    recoveryPlace.current?.quoteTaken();
    return allowed;
  }, []);
  const retried = useCallback(() => pendingQuote.current?.retried(), []);
  useEffect(() => {
    if (quoteName === undefined) return undefined;
    let stopTouch: (() => void) | undefined;
    const unsubscribe = onQuote(quoteName, () => {
      stopTouch?.();
      const opening = retry.current ?? toggle.current;
      const turn = opening?.closest("[data-turn], [data-ask-card]") ?? opening?.parentElement;
      let source = document.activeElement;
      let retried: Element | undefined;
      let touch: { readonly watch: AbortController; ended: boolean } | undefined;
      const endTouch = () => {
        touch?.watch.abort();
        touch = undefined;
      };
      stopTouch = endTouch;
      // A removal, disable or hide can leave no focus event for the watch.
      const lost = () =>
        source !== null &&
        source !== document.body &&
        source !== retried &&
        !causedByReader(source) &&
        (focusLost() ||
          !source.isConnected ||
          source.matches(":disabled") ||
          source.closest("[hidden]") !== null);
      const landing: AbortSignal = quoteFocus.grant(
        (into) => {
          if (lost() || turn?.contains(into) !== true) return false;
          if (into instanceof Element) source = into;
          return true;
        },
        (event) => {
          if (lost() || touch !== undefined || !continuesQuoteRetry(event, retry.current)) {
            endTouch();
            return false;
          }
          if (typeof TouchEvent !== "undefined" && event instanceof TouchEvent) {
            const identifier = event.changedTouches[0]?.identifier;
            if (identifier === undefined) return false;
            const watch = new AbortController();
            touch = { watch, ended: false };
            landing.addEventListener("abort", () => watch.abort(), {
              once: true,
              signal: watch.signal,
            });
            const options = { capture: true, passive: true, signal: watch.signal };
            // The browser decides activation at click; movement alone can still end in a tap.
            for (const type of ["touchcancel", "pointercancel", "scroll", "contextmenu"]) {
              window.addEventListener(type, quoteFocus.take, options);
            }
            window.addEventListener(
              "touchend",
              (ended) => {
                if (
                  ended.touches.length !== 0 ||
                  ended.changedTouches.length !== 1 ||
                  ended.changedTouches[0]?.identifier !== identifier
                ) {
                  quoteFocus.take();
                } else if (touch !== undefined) {
                  touch.ended = true;
                }
              },
              options
            );
          }
          return true;
        }
      );
      const quiet = () =>
        landing.aborted ||
        touch !== undefined ||
        lost() ||
        (!focusLost() && turn?.contains(document.activeElement) !== true);
      pendingQuote.current = {
        quiet,
        region: turn?.parentElement ?? null,
        retried: () => {
          if (lost() || (touch !== undefined && !touch.ended)) quoteFocus.take();
          endTouch();
          // Retry's own removal belongs to this read, even when Safari focuses no button.
          source = retry.current;
          retried = source ?? undefined;
        },
        take: () => {
          // A touch only continues the landing once its native click activates this Retry.
          // See the module doc of components/focus-place.ts.
          const blocked = quiet();
          endTouch();
          return quoteFocus.take() && !blocked;
        },
      };
      openComposer();
    });
    return () => {
      unsubscribe();
      stopTouch?.();
    };
  }, [openComposer, quoteFocus, quoteName, retry, toggle]);
  return {
    quiet: quietQuote,
    recoveryPlace,
    region: pendingQuote.current?.region ?? null,
    retried,
    takeQuoteFocus,
  };
}

/** Retry's activation keys and primary press, or a single touch awaiting its native activation. */
function continuesQuoteRetry(event: Event, retry: HTMLButtonElement | null): boolean {
  if (retry === null || !(event.target instanceof Node) || !retry.contains(event.target)) {
    return false;
  }
  if (event instanceof PointerEvent) return event.button === 0;
  if (typeof TouchEvent !== "undefined" && event instanceof TouchEvent) {
    return (
      event.type === "touchstart" && event.touches.length === 1 && event.changedTouches.length === 1
    );
  }
  return (
    event instanceof KeyboardEvent &&
    !event.altKey &&
    !event.ctrlKey &&
    !event.metaKey &&
    (event.key === "Enter" || event.key === " ")
  );
}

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
