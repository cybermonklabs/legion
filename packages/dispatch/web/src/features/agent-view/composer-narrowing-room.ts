import { HeldFloor } from "../../hooks/held-floor";
import { paneElement } from "./workspace-focus";

export interface ComposerNarrowingRoom {
  readonly commit: (caused: boolean) => void;
  readonly release: () => void;
}

function reserveComposerRoom(pane: HTMLElement): ComposerNarrowingRoom | null {
  const input = pane.querySelector<HTMLTextAreaElement>("textarea[data-agent-message]");
  if (input === null) return null;
  const footer = pane.querySelector<HTMLElement>("[data-agent-footer]");
  const floors: HeldFloor[] = [];
  const width = window.innerWidth;
  const windowHeight = window.innerHeight;
  const visual = window.visualViewport;
  const visualWidth = visual?.width;
  const visualHeight = visual?.height;
  const maximum = Number.parseFloat(getComputedStyle(input).maxHeight);
  let released = false;
  let listening: AbortController | undefined;
  let frame = 0;
  const pointers = new Set<number>();
  const release = () => {
    released = true;
    listening?.abort();
    listening = undefined;
    cancelAnimationFrame(frame);
    frame = 0;
    pointers.clear();
    for (const floor of floors) floor.release();
  };
  for (const box of [input.value === "" ? null : input, footer]) {
    if (box === null) continue;
    const height = box.getBoundingClientRect().height;
    if (height <= 0) continue;
    const floor = new HeldFloor({
      watchedElements: (held) => new Set<Element>([held, pane]),
      mutationRoot: () => pane,
      mutationOptions: {
        attributes: true,
        attributeFilter: ["class", "style", "data-keyboard", "data-pane", "inert"],
        childList: true,
        subtree: true,
      },
      shouldRelease: (held) => {
        const nextMaximum = Number.parseFloat(getComputedStyle(input).maxHeight);
        const ended =
          !held.isConnected ||
          pane.getAttribute("data-pane") !== "left" ||
          pane.closest("[hidden],[inert]") !== null ||
          window.innerWidth !== width ||
          window.innerHeight !== windowHeight ||
          visual?.width !== visualWidth ||
          visual?.height !== visualHeight ||
          (Number.isFinite(nextMaximum) && (!Number.isFinite(maximum) || nextMaximum < maximum));
        if (ended) release();
        return ended;
      },
    });
    floor.hold(box, height);
    floors.push(floor);
  }
  if (floors.length === 0) return null;
  const check = () => {
    for (const floor of floors) floor.check();
  };
  const afterClick = () => {
    if (frame !== 0) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      if (pointers.size === 0) release();
    });
  };
  return {
    release,
    commit: (caused) => {
      if (released || listening !== undefined) return;
      if (caused) {
        release();
        return;
      }
      listening = new AbortController();
      const options = { capture: true, signal: listening.signal };
      for (const type of ["beforeinput", "input", "paste", "drop", "submit"] as const) {
        document.addEventListener(type, release, options);
      }
      document.addEventListener(
        "keydown",
        () => {
          if (pointers.size === 0) release();
          else afterClick();
        },
        options
      );
      document.addEventListener(
        "pointerdown",
        (event) => {
          pointers.add(event.pointerId);
          cancelAnimationFrame(frame);
          frame = 0;
        },
        options
      );
      document.addEventListener("pointerup", (event) => pointers.delete(event.pointerId), options);
      document.addEventListener(
        "pointercancel",
        (event) => {
          pointers.delete(event.pointerId);
          afterClick();
        },
        options
      );
      document.addEventListener("click", afterClick, options);
      visual?.addEventListener("resize", check, { signal: listening.signal });
      for (const floor of floors) floor.watch();
      check();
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
