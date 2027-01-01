/** @stack none: one reading of "the row stood still" over the frames a page paints, for the tree's
 *  cases that press, answer or refuse and must move no row below. It fails on too few frames, on a
 *  frame without the row and on any frame that draws the row 1 px or more from its place. Its step
 *  form reads "the row moved once, by this much, in this frame, and stood still before and after". */

import type { Page } from "@playwright/test";

/** One painted frame: when it was read, the watched edge of the row, or null when no such row is
 *  drawn, and, when a mark is watched, the room the mark takes, or null when it is not drawn. */
export interface StillFrame {
  readonly at: number;
  readonly place: number | null;
  readonly mark?: number | null;
}

/** What a watch reads: `edge`, the row's top (the default) or bottom; `mark`, an element whose room
 *  is read in each frame too; `name`, so that several watches run at once, one per name. */
export interface RowWatch {
  readonly edge?: "bottom" | "top";
  readonly mark?: string;
  readonly name?: string;
}

/** One step of the row: from the frame at index `at` on, it stands `size` px from its place. */
export interface RowStep {
  readonly at: number;
  readonly size: number;
}

/** Fewer frames than this say nothing about the row, so a reading over them is a fault. */
export const FEWEST_STILL_FRAMES = 5;

declare global {
  interface Window {
    stillFrames?: Record<string, StillFrame[]>;
    stillWatch?: Record<string, number>;
  }
}

function placeFaults(
  frames: readonly StillFrame[],
  before: number,
  step: RowStep | undefined,
  fewest: number
): string[] {
  const faults: string[] = [];
  if (!Number.isFinite(before)) faults.push("the row's place before the act was not read");
  if (frames.length < fewest)
    faults.push(`${frames.length} frames were read, fewer than ${fewest}`);
  if (
    step !== undefined &&
    !(Number.isInteger(step.at) && step.at >= 0 && step.at < frames.length)
  ) {
    faults.push(`the step's frame ${step.at} is not among the ${frames.length} frames read`);
  }
  for (const [index, { at, place }] of frames.entries()) {
    const when = `frame ${index} at ${Math.round(at)} ms`;
    const stepped = step !== undefined && index >= step.at;
    const off = place === null ? Number.NaN : place - before - (stepped ? (step?.size ?? 0) : 0);
    if (place === null || !Number.isFinite(place)) {
      faults.push(`${when}: the row is not drawn`);
    } else if (Math.abs(off) >= 1) {
      const where =
        step === undefined
          ? ""
          : stepped
            ? ` after the step of ${step.size} px`
            : " before the step";
      faults.push(`${when}: the row stands ${Math.round(off * 10) / 10} px from its place${where}`);
    }
  }
  return faults;
}

/** The faults in a reading of frames against the row's place before the act, one line each, naming
 *  the frame; none means the row stood still. */
export function stillFaults(
  frames: readonly StillFrame[],
  before: number,
  fewest = FEWEST_STILL_FRAMES
): string[] {
  return placeFaults(frames, before, undefined, fewest);
}

/** The faults in a reading that should show one step: the row at its place in every frame before
 *  `step.at`, and `step.size` px from it in that frame and every one after. */
export function stepFaults(
  frames: readonly StillFrame[],
  before: number,
  step: RowStep,
  fewest = FEWEST_STILL_FRAMES
): string[] {
  return placeFaults(frames, before, step, fewest);
}

/** The step a watched mark brings: "drawn", the first frame that draws it, by the room it takes
 *  there; "gone", the first frame without it after one with it, by minus the room it took there. */
export function markStep(
  frames: readonly StillFrame[],
  change: "drawn" | "gone"
): RowStep | undefined {
  for (const [index, { mark }] of frames.entries()) {
    const previous = index === 0 ? undefined : frames[index - 1]?.mark;
    if (change === "drawn" && mark !== null && mark !== undefined) return { at: index, size: mark };
    if (change === "gone" && mark === null && previous !== null && previous !== undefined) {
      return { at: index, size: -previous };
    }
  }
  return undefined;
}

/** From now on reads, after each frame the page paints, the edge of the row that `selector` names,
 *  looked up again each time, so a row drawn anew is still read and a row gone reads as null. With
 *  `mark`, it also reads the room the element it names takes in its parent: from the end of the
 *  element before it, gap included, to its own end. A new watch of the same name stops the one
 *  before; watches of other names go on. */
export async function watchRow(
  page: Page,
  selector: string,
  { edge = "top", mark, name = "row" }: RowWatch = {}
): Promise<void> {
  await page.evaluate(
    ({ edge, mark, name, selector }) => {
      const watches = window.stillWatch ?? {};
      window.stillWatch = watches;
      const mine = (watches[name] ?? 0) + 1;
      watches[name] = mine;
      const frames: StillFrame[] = [];
      window.stillFrames = { ...window.stillFrames, [name]: frames };
      const roomOf = (element: Element | null): number | null => {
        if (element === null) return null;
        const end = element.getBoundingClientRect().bottom;
        const start =
          element.previousElementSibling?.getBoundingClientRect().bottom ??
          element.getBoundingClientRect().top;
        return end - start;
      };
      const read = () => {
        if (watches[name] !== mine) return;
        const box = document.querySelector(selector)?.getBoundingClientRect();
        window.stillFrames?.[name]?.push({
          at: performance.now(),
          place: box === undefined ? null : box[edge],
          ...(mark === undefined ? {} : { mark: roomOf(document.querySelector(mark)) }),
        });
        requestAnimationFrame(() => setTimeout(read, 0));
      };
      requestAnimationFrame(() => setTimeout(read, 0));
    },
    { edge, mark, name, selector }
  );
}

/** The frames a watch read since it began or since the last call; the reading goes on. */
export function takeFrames(page: Page, name = "row"): Promise<StillFrame[]> {
  return page.evaluate((name) => window.stillFrames?.[name]?.splice(0) ?? [], name);
}
