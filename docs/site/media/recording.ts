import type { BrowserContext, Locator, Page } from "@playwright/test";

export interface NarrationLine {
  readonly at: number | string;
  readonly text: string;
}

interface SectionBase {
  readonly id: string;
  readonly narration: readonly NarrationLine[];
}

export type Cue = (name: string) => void;

export interface BrowserSection<Seeded> extends SectionBase {
  readonly open: (page: Page, seeded: Seeded) => Promise<void>;
  readonly act: (page: Page, seeded: Seeded, cue: Cue) => Promise<void>;
  readonly finish?: (page: Page, seeded: Seeded) => Promise<void>;
  readonly allowEmpty?: readonly string[];
}

export interface CastSection extends SectionBase {
  readonly cast: string;
  readonly window?: readonly [number, number];
}

export interface Walkthrough<Seeded> {
  readonly title: string;
  readonly seed?: () => Promise<Seeded>;
  readonly sections: readonly (BrowserSection<Seeded> | CastSection)[];
  readonly pronounce?: Readonly<Record<string, string>>;
  readonly poster?: "first" | "last";
}

const GLIDE_MS = 450;

export async function drawPointer(context: BrowserContext): Promise<void> {
  await context.addInitScript((glide: number) => {
    const install = () => {
      const pointer = document.createElement("div");
      pointer.setAttribute("aria-hidden", "true");
      pointer.innerHTML =
        '<svg width="24" height="24" viewBox="0 0 24 24"><path d="M4 2l6.5 19 2.6-7.6L20.6 11z" ' +
        'fill="#0f172a" stroke="#fff" stroke-width="1.6" stroke-linejoin="round"/></svg>';
      Object.assign(pointer.style, {
        left: "0",
        pointerEvents: "none",
        position: "fixed",
        top: "0",
        transform: "translate(-80px, -80px)",
        transition: `transform ${glide}ms ease-in-out`,
        zIndex: "2147483647",
      });
      document.documentElement.append(pointer);
      window.addEventListener(
        "mousemove",
        (event) => {
          pointer.style.transform = `translate(${event.clientX - 4}px, ${event.clientY - 2}px)`;
        },
        true
      );
      window.addEventListener(
        "mousedown",
        () => pointer.firstElementChild?.animate([{ scale: 1 }, { scale: 0.8 }, { scale: 1 }], 220),
        true
      );
    };
    if (document.readyState === "loading") window.addEventListener("DOMContentLoaded", install);
    else install();
  }, GLIDE_MS);
}

export async function pointTo(page: Page, target: Locator): Promise<void> {
  const box = await target.boundingBox();
  if (box === null) throw new Error("pointTo: the target is not rendered");
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("pointTo: the page has no viewport");
  if (box.y < 0 || box.x < 0 || box.y + box.height > viewport.height) {
    throw new Error(
      `pointTo: the target is off screen (top ${Math.round(box.y)} px, height ` +
        `${Math.round(box.height)} px, viewport ${viewport.height} px); scrollBy to it first.`
    );
  }
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, { steps: 8 });
  await page.waitForTimeout(GLIDE_MS + 50);
}

export async function ring(page: Page, target: Locator): Promise<void> {
  const box = await target.boundingBox();
  if (box === null) throw new Error("ring: the target is not rendered");
  await page.evaluate(
    ({ box, glide }) => {
      const pad = { x: 6, y: 3 };
      const place = {
        height: `${box.height + 2 * pad.y}px`,
        left: `${box.x - pad.x}px`,
        top: `${box.y - pad.y}px`,
        width: `${box.width + 2 * pad.x}px`,
      };
      let outline = document.getElementById("walkthrough-ring");
      if (outline === null) {
        outline = document.createElement("div");
        outline.id = "walkthrough-ring";
        outline.setAttribute("aria-hidden", "true");
        Object.assign(outline.style, {
          ...place,
          border: "2px solid #2563eb",
          borderRadius: "8px",
          boxShadow: "0 0 0 3px rgb(37 99 235 / 0.2)",
          opacity: "0",
          pointerEvents: "none",
          position: "fixed",
          transition: ["opacity", "left", "top", "width", "height"]
            .map((property) => `${property} ${glide}ms ease-in-out`)
            .join(", "),
          zIndex: "2147483646",
        });
        document.documentElement.append(outline);
        outline.getBoundingClientRect();
      }
      Object.assign(outline.style, { ...place, opacity: "1" });
      const placed = outline;
      window.addEventListener("scroll", () => Object.assign(placed.style, { opacity: "0" }), {
        capture: true,
        once: true,
      });
    },
    { box, glide: GLIDE_MS }
  );
  await page.waitForTimeout(GLIDE_MS + 50);
}

export async function highlight(page: Page, target: Locator): Promise<void> {
  await Promise.all([ring(page, target), pointTo(page, target)]);
}

export async function scrollBy(page: Page, pixels: number): Promise<void> {
  const steps = Math.max(1, Math.round(Math.abs(pixels) / 24));
  for (let step = 0; step < steps; step++) {
    await page.mouse.wheel(0, pixels / steps);
    await page.waitForTimeout(16);
  }
  await page.waitForTimeout(150);
}

export function linger(page: Page, seconds: number): Promise<void> {
  return page.waitForTimeout(seconds * 1000);
}
