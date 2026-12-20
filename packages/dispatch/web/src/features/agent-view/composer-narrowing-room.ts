import { HeldFloor } from "../../hooks/held-floor";
import { paneElement } from "./workspace-focus";

export interface ComposerNarrowingRoom {
  readonly commit: (caused: boolean) => void;
  readonly release: () => void;
}

/** Reserves the split's rendered draft height before its columns go. Without this room,
 *  unwrapping the draft gives the following transcript more viewport and moves its offset. */
export function reserveComposerRoom(pane: HTMLElement): ComposerNarrowingRoom | null {
  const input = pane.querySelector<HTMLTextAreaElement>("textarea[data-agent-message]");
  if (input === null || input.value === "") return null;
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
  const pointers = new Set<number>();
  const stop = () => {
    released = true;
    listening?.abort();
    listening = undefined;
    cancelAnimationFrame(frame);
    frame = 0;
    pointers.clear();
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
  // A pointer's focus precedes its click. Keep the controls in place until activation finishes,
  // including a second pointer press that starts before the first click's frame runs.
  const afterClick = () => {
    if (frame !== 0) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      if (pointers.size === 0) release();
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
      visual?.addEventListener("resize", () => floor.check(), { signal: listening.signal });
      floor.watch();
      floor.check();
    },
  };
}

/** The room the pane area's measure leaves for its retained left composer, from the room it held
 *  (`room`). A changed width too narrow for two panes (`narrow`) while the right pane is drawn is
 *  a narrowing that will take that pane away, so the left pane's room is reserved anew. A width
 *  that fits two panes while the right pane is still drawn means React never committed the
 *  narrowing a held room was reserved for, as when the area narrows and widens again before that
 *  commit, so the room is let go: no commit would ever release it. Any other measure keeps it. */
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
