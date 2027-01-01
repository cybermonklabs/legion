import type { Page } from "./test";

export interface HeightMotion {
  readonly elapsedMs: number;
  readonly pixels: number;
}

declare global {
  interface Window {
    __askHeightMotion: (element: Element | undefined) => HeightMotion;
  }
}

export function heightTransitionFrames(elapsedMs: number): number {
  return Math.max(1, Math.round(elapsedMs / (1_000 / 60)));
}

export function movementWithHeightTransition(pixels: number, motion: HeightMotion): number {
  const jump = pixels - motion.pixels;
  const eased = motion.pixels / heightTransitionFrames(motion.elapsedMs);
  const total = jump + eased;
  return Math.abs(jump) > Math.abs(total) ? jump : total;
}

export function observeAskHeight(page: Page): Promise<void> {
  return page.evaluate(() => {
    interface Transition {
      animation: CSSTransition;
      duration: number;
      easing: string;
      distance: number;
    }

    interface Active {
      transition: Transition;
      elapsed: number;
      endedAt?: number;
    }

    const effect = new KeyframeEffect(null, [], { fill: "both" });
    const clock = new Animation(effect);
    let last: Active | undefined;
    let observed: Element | undefined;
    let elapsedMs = 0;
    let pixels = 0;

    function activeOn(element: Element): Active | undefined {
      const animation = element
        .getAnimations()
        .find(
          (candidate) =>
            candidate instanceof CSSTransition && candidate.transitionProperty === "height"
        );
      if (!(animation instanceof CSSTransition) || typeof animation.currentTime !== "number")
        return;
      if (last?.transition.animation === animation) {
        return { transition: last.transition, elapsed: animation.currentTime };
      }
      if (!(animation.effect instanceof KeyframeEffect)) return;
      const [from, to] = animation.effect.getKeyframes();
      const { duration, easing } = animation.effect.getTiming();
      if (from === undefined || to === undefined || typeof duration !== "number") return;
      const distance = parseFloat(String(to.height)) - parseFloat(String(from.height));
      if (!Number.isFinite(distance)) return;
      const keyframeEasing = from.easing ?? "linear";
      const transition = {
        animation,
        duration,
        easing: keyframeEasing === "linear" ? (easing ?? "linear") : keyframeEasing,
        distance,
      };
      return { transition, elapsed: animation.currentTime };
    }

    function travelled(transition: Transition, from: number, to: number): number {
      effect.updateTiming({ duration: transition.duration, easing: transition.easing });
      clock.currentTime = from;
      const start = effect.getComputedTiming().progress ?? 0;
      clock.currentTime = to;
      const end = effect.getComputedTiming().progress ?? 0;
      return transition.distance * (end - start);
    }

    function advance(element: Element): void {
      const current = activeOn(element);
      if (last !== undefined) {
        const end =
          current?.transition === last.transition
            ? current.elapsed
            : (last.endedAt ??
              (last.transition.animation.playState === "finished"
                ? last.transition.duration
                : last.elapsed));
        elapsedMs += Math.max(0, end - last.elapsed);
        pixels += travelled(last.transition, last.elapsed, end);
      }
      if (current !== undefined && current.transition !== last?.transition) {
        elapsedMs += current.elapsed;
        pixels += travelled(current.transition, 0, current.elapsed);
      }
      last = current;
    }

    document.addEventListener("transitionrun", (event) => {
      if (
        observed !== undefined &&
        event.target === observed &&
        event.propertyName === "height" &&
        event.pseudoElement === ""
      ) {
        advance(observed);
      }
    });

    function recordEnd(event: TransitionEvent): void {
      if (
        last !== undefined &&
        event.target === observed &&
        event.propertyName === "height" &&
        event.pseudoElement === ""
      ) {
        last.endedAt ??= event.elapsedTime * 1_000;
      }
    }
    document.addEventListener("transitionend", recordEnd);
    document.addEventListener("transitioncancel", recordEnd);

    window.__askHeightMotion = (element) => {
      if (element !== observed) {
        observed = element;
        last = element === undefined ? undefined : activeOn(element);
        elapsedMs = 0;
        pixels = 0;
      } else if (element !== undefined) {
        advance(element);
      }
      const motion = { elapsedMs, pixels };
      elapsedMs = 0;
      pixels = 0;
      return motion;
    };
  });
}
