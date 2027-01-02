import { placeCaret } from "./editor";
import { expect, type Locator, type Page } from "./test";

const largeOutline = Array.from({ length: 4_391 }, (_, index) => `Sample ${index + 1}`).join(
  "\n\n"
);

export const outlineTimingFixtures = [
  {
    name: "4,392 blocks",
    body: largeOutline,
    rows: 4_392,
    target: ":scope > p",
    text: "Sample 1",
    splitText: "Sample 1",
  },
  {
    name: "a 620-row table",
    body: `| Flower | Colour |\n| --- | --- |\n${Array.from({ length: 619 }, (_, index) => `| Flower ${index + 1} | Gold |`).join("\n")}`,
    rows: 2,
    target: "tr > td:first-child > p",
    text: "Flower 1",
    splitText: "Typing perch",
  },
] as const;

export async function setOutlineTimingViewport(page: Page): Promise<void> {
  const viewport = page.viewportSize();
  if (!viewport) throw new Error("Outline timing needs a fixed viewport");
  await page.setViewportSize({ ...viewport, width: viewport.width < 800 ? 390 : 1440 });
}

export async function observeOutlinePaint(
  target: Locator,
  change:
    | { text: string; input?: "x" | "Enter"; native?: boolean; legacy?: boolean }
    | { folded: boolean },
  delay = Number(process.env.OUTLINE_LOCAL_DELAY_MS ?? 0)
) {
  return target.evaluateHandle(
    (element, { change, delay }) => {
      const parent = element.parentElement;
      if (!parent) throw new Error("The observed block has no parent");
      const fold = "folded" in change;
      const enter = !fold && change.input === "Enter";
      const watchNative = enter && change.native === true;
      const eventType = fold ? "pointerup" : change.input ? "keydown" : undefined;
      const { promise, resolve } = Promise.withResolvers<{
        inputAt: number | null;
        nativeEnterCanceled: boolean | null;
        paintAt: number;
      } | null>();
      let inputAt: number | null = null;
      let nativeEnterCanceled: boolean | null = null;
      const onBeforeInput = (event: InputEvent) => {
        if (event.inputType === "insertParagraph") nativeEnterCanceled = event.defaultPrevented;
      };
      const onInput = (event: Event) => {
        if (!fold && (!(event instanceof KeyboardEvent) || event.key !== change.input)) return;
        inputAt = performance.timeOrigin + performance.now();
        if (delay > 0) {
          const until = performance.now() + delay;
          while (performance.now() < until) {}
        }
      };
      const matches = () => {
        if (fold) return element.getAttribute("hidden") === (change.folded ? "until-found" : null);
        const paragraph = parent.contains(element) ? element : parent.querySelector("p");
        if (!paragraph) return false;
        const copy = paragraph.cloneNode(true) as Element;
        for (const chrome of copy.querySelectorAll('[contenteditable="false"]')) chrome.remove();
        if (copy.textContent !== change.text) return false;
        if (!enter) return true;
        const inserted = paragraph.nextElementSibling;
        if (!inserted?.matches("p") || inserted.textContent !== "") return false;
        if (change.legacy) return true;
        const id = inserted.getAttribute("data-block-id");
        return (
          inserted.getAttribute("data-outline-row") === "paragraph" &&
          id !== null &&
          id !== paragraph.getAttribute("data-block-id")
        );
      };
      const observer = new MutationObserver(() => {
        if ((eventType !== undefined && inputAt === null) || !matches()) return;
        stop();
        requestAnimationFrame(() => {
          setTimeout(() => {
            clearTimeout(timeout);
            resolve({
              inputAt,
              nativeEnterCanceled,
              paintAt: performance.timeOrigin + performance.now(),
            });
          }, 0);
        });
      });
      const stop = () => {
        observer.disconnect();
        if (eventType !== undefined) window.removeEventListener(eventType, onInput, true);
        if (watchNative) document.removeEventListener("beforeinput", onBeforeInput);
      };
      const timeout = setTimeout(() => {
        stop();
        resolve(null);
      }, 3_000);
      if (eventType !== undefined) window.addEventListener(eventType, onInput, true);
      if (watchNative) document.addEventListener("beforeinput", onBeforeInput);
      observer.observe(enter ? parent : element, {
        attributes: fold || enter,
        characterData: !fold,
        childList: !fold,
        subtree: !fold,
      });
      return { paint: promise };
    },
    { change, delay }
  );
}

export async function measureOutlineEnter(
  page: Page,
  paragraph: Locator,
  text: string,
  { native, legacy = false }: { native: boolean; legacy?: boolean }
): Promise<number> {
  await paragraph.scrollIntoViewIfNeeded();
  await placeCaret(page, "after", text, paragraph);
  await expect(paragraph).toHaveText(text);
  await expect(paragraph).toBeInViewport();
  const observation = await observeOutlinePaint(
    paragraph,
    { input: "Enter", native, legacy, text },
    legacy ? 0 : undefined
  );
  await page.keyboard.press("Enter");
  const measured = await observation.evaluate(({ paint }) => paint);
  await observation.dispose();
  if (!measured || measured.inputAt === null) throw new Error("The new paragraph did not paint");
  if (native)
    expect(measured.nativeEnterCanceled, "native insertParagraph is left to WebKit").toBe(false);
  const inserted = paragraph.locator("xpath=following-sibling::*[1]");
  await expect(inserted).toHaveText("");
  await page.keyboard.press("x");
  await expect(inserted).toHaveText("x");
  return measured.paintAt - measured.inputAt;
}
