import { HeldFloor } from "../../hooks/held-floor";
import { paneElement } from "./workspace-focus";

export interface ComposerNarrowingRoom {
  readonly commit: (caused: boolean) => void;
  readonly release: () => void;
}

interface HeldHeight {
  readonly box: HTMLElement;
  readonly priority: string;
  readonly value: string;
}

function holdBesideTranscript(pane: HTMLElement): readonly HeldHeight[] {
  const boxes: HTMLElement[] = [];
  for (
    let kept = pane.querySelector<HTMLElement>("[data-live-thread]");
    kept !== null && kept !== pane;
    kept = kept.parentElement
  ) {
    for (const box of kept.parentElement?.children ?? []) {
      if (box !== kept && box instanceof HTMLElement) boxes.push(box);
    }
  }
  const measured = boxes.map((box) => ({ box, height: box.getBoundingClientRect().height }));
  return measured.map(({ box, height }) => {
    const held = {
      box,
      priority: box.style.getPropertyPriority("min-height"),
      value: box.style.getPropertyValue("min-height"),
    };
    box.style.setProperty("min-height", `${height}px`);
    return held;
  });
}

function letGo(held: readonly HeldHeight[]): void {
  for (const { box, priority, value } of held) {
    if (value === "") box.style.removeProperty("min-height");
    else box.style.setProperty("min-height", value, priority);
  }
}

function reserveComposerRoom(pane: HTMLElement): ComposerNarrowingRoom | null {
  const input = pane.querySelector<HTMLTextAreaElement>("textarea[data-agent-message]");
  if (input === null) return null;
  const height = input.getBoundingClientRect().height;
  if (height <= 0) return null;
  const width = window.innerWidth;
  const windowHeight = window.innerHeight;
  const visual = window.visualViewport;
  const visualWidth = visual?.width;
  const visualHeight = visual?.height;
  const maximum = Number.parseFloat(getComputedStyle(input).maxHeight);
  let released = false;
  let listening: AbortController | undefined;
  let frame = 0;
  const chrome = holdBesideTranscript(pane);
  const stop = () => {
    if (!released) letGo(chrome);
    released = true;
    listening?.abort();
    listening = undefined;
    cancelAnimationFrame(frame);
    frame = 0;
  };
  const floor = new HeldFloor({
    watchedElements: (box) => new Set<Element>([box, pane]),
    mutationRoot: () => pane,
    mutationOptions: {
      attributes: true,
      attributeFilter: ["class", "style", "data-keyboard", "data-pane", "inert"],
      childList: true,
      subtree: true,
    },
    shouldRelease: (box) => {
      const nextMaximum = Number.parseFloat(getComputedStyle(box).maxHeight);
      const ended =
        !box.isConnected ||
        pane.getAttribute("data-pane") !== "left" ||
        pane.closest("[hidden],[inert]") !== null ||
        window.innerWidth !== width ||
        window.innerHeight !== windowHeight ||
        visual?.width !== visualWidth ||
        visual?.height !== visualHeight ||
        (Number.isFinite(nextMaximum) && (!Number.isFinite(maximum) || nextMaximum < maximum));
      if (ended) stop();
      return ended;
    },
  });
  const release = () => {
    stop();
    floor.release();
  };
  const afterPress = () => {
    if (frame !== 0) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      release();
    });
  };
  floor.hold(input, height);
  return {
    release,
    commit: (caused) => {
      if (released || listening !== undefined) return;
      if (caused) {
        release();
        return;
      }
      listening = new AbortController();
      const { signal } = listening;
      const options = { capture: true, signal };
      for (const type of [
        "beforeinput",
        "input",
        "paste",
        "drop",
        "submit",
        "wheel",
        "keydown",
      ] as const) {
        document.addEventListener(type, release, options);
      }
      for (const type of [
        "pointerup",
        "pointercancel",
        "click",
        "auxclick",
        "contextmenu",
      ] as const) {
        document.addEventListener(type, afterPress, options);
      }
      document.addEventListener(
        "pointerdown",
        () => {
          cancelAnimationFrame(frame);
          frame = 0;
        },
        options
      );
      document.addEventListener(
        "visibilitychange",
        () => {
          if (document.visibilityState === "hidden") release();
        },
        options
      );
      window.addEventListener(
        "blur",
        (event) => {
          if (!(event.target instanceof Node)) release();
        },
        { signal }
      );
      visual?.addEventListener("resize", () => floor.check(), { signal });
      floor.watch();
      floor.check();
    },
  };
}

export function measuredComposerRoom(
  room: ComposerNarrowingRoom | null,
  area: HTMLElement,
  narrow: boolean,
  changed: boolean
): ComposerNarrowingRoom | null {
  if (paneElement(area, "right") === null || (narrow && !changed)) return room;
  room?.release();
  if (!narrow) return null;
  const retained = paneElement(area, "left");
  return retained === null ? null : reserveComposerRoom(retained);
}
