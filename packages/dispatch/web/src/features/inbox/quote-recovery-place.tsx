import {
  Component,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useMemo,
  useRef,
} from "react";
import { READER_ACTS } from "../../components/reader-acts";
import { focusLost } from "../../lib/focus-loss";
import { AnchoringHold } from "../../lib/native-anchoring";
import { causedByReader } from "../../lib/reader-press";
import { focusIsLoose, watchFocusLeaving } from "../../lib/roving";
import { onQuote } from "../threads/quote-reply";

function useQuoteLanding() {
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
      let retriedSource: Element | undefined;
      let touch: { readonly watch: AbortController; ended: boolean } | undefined;
      const endTouch = () => {
        touch?.watch.abort();
        touch = undefined;
      };
      stopTouch = endTouch;
      const lost = () =>
        source !== null &&
        source !== document.body &&
        source !== retriedSource &&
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
        (!focusLost() &&
          !focusIsLoose(turn ?? null) &&
          turn?.contains(document.activeElement) !== true);
      pendingQuote.current = {
        quiet,
        region: turn?.parentElement ?? null,
        retried: () => {
          if (lost() || (touch !== undefined && !touch.ended)) quoteFocus.take();
          endTouch();
          source = retry.current;
          retriedSource = source ?? undefined;
        },
        take: () => {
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

export class QuoteRecoveryPlace extends Component<QuoteRecoveryPlaceProps, object, null> {
  private readonly anchoring = new AnchoringHold();

  getSnapshotBeforeUpdate(): null {
    const { pending, quiet, region } = this.props;
    if (pending && quiet() && region !== null && !this.anchoring.held) {
      this.anchoring.hold(region);
    }
    return null;
  }

  componentDidUpdate(): void {
    if (!this.props.pending) this.quoteTaken();
  }

  componentWillUnmount(): void {
    this.anchoring.release();
  }

  quoteTaken(): void {
    this.anchoring.releaseAfterRendering();
  }

  render(): ReactNode {
    return this.props.children;
  }
}
