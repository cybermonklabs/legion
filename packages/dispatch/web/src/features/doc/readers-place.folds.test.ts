import { afterEach, expect, spyOn, test } from "bun:test";
import { keepTheReadersPlace } from "@legion/design/shell/readers-place";
import {
  holdThePagePortForEachRow,
  pageOf,
  restoreTheBrowser,
} from "@legion/design/testing/readers-place-harness";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";

// The document outliner's folds, as Dispatch gives them to the package's keeper of the reader's
// place (`configureDesign`'s `folds`, `__tests__/setup.ts`): its rows are the package's
// (`packages/design/tests/shell/readers-place.test.ts`), and so are the page and the browser these
// rows stand in (the harness).
holdThePagePortForEachRow();
afterEach(restoreTheBrowser);

for (const initiallyFolded of [true, false]) {
  test(`a Markdown body ${initiallyFolded ? "initially folded" : "folded while kept"} reads no hidden boxes, scrolls nothing as it grows, and resumes after unfolding`, () => {
    const page = pageOf(3, 0);
    page.scrollTo(1_250);
    const shell = document.createElement("section");
    page.drawn.before(shell);
    shell.append(page.drawn);
    if (initiallyFolded) shell.setAttribute(OUTLINE_HIDDEN_ATTR, "");
    let hiddenReads = 0;
    const restore: (() => void)[] = [];
    for (const element of [page.drawn, ...page.drawn.children]) {
      const bounds = element.getBoundingClientRect.bind(element);
      const rects = element.getClientRects.bind(element);
      const boundsSpy = spyOn(element, "getBoundingClientRect").mockImplementation(() => {
        if (shell.hasAttribute(OUTLINE_HIDDEN_ATTR)) hiddenReads++;
        return bounds();
      });
      const rectsSpy = spyOn(element, "getClientRects").mockImplementation(() => {
        if (shell.hasAttribute(OUTLINE_HIDDEN_ATTR)) hiddenReads++;
        return rects();
      });
      restore.push(() => {
        boundsSpy.mockRestore();
        rectsSpy.mockRestore();
      });
    }
    const release = keepTheReadersPlace(page.drawn);
    try {
      if (!initiallyFolded) {
        page.grow(0, 20);
        page.resized();
        expect(page.scrollY()).toBe(1_270);
        shell.setAttribute(OUTLINE_HIDDEN_ATTR, "");
      }
      const foldedAt = page.scrollY();
      page.grow(0, 200);
      page.resized();
      expect(page.scrollY()).toBe(foldedAt);
      // The scroll listener must stand down too, without waiting for the fold's mutation.
      page.scrollTo(foldedAt + 10);
      page.grow(0, 50);
      page.resized();
      expect(page.scrollY()).toBe(foldedAt + 10);
      expect(hiddenReads).toBe(0);
      shell.removeAttribute(OUTLINE_HIDDEN_ATTR);
      page.resized();
      expect(page.scrollY()).toBe(foldedAt + 10);
      page.grow(0, 40);
      page.resized();
      expect(page.scrollY()).toBe(foldedAt + 50);
    } finally {
      release();
      for (const putBack of restore) putBack();
      shell.remove();
    }
  });
}

for (const trigger of ["resize", "scroll"] as const) {
  test(`a kept block folded inside a visible root is replaced by a visible place on ${trigger} without reading its hidden boxes`, () => {
    const page = pageOf(40, 0);
    page.scrollTo(1_250);
    const kept = page.drawn.children[12];
    const shell = document.createElement("section");
    const box = kept.getBoundingClientRect();
    shell.getBoundingClientRect = () => new DOMRect(0, box.top, 600, 0);
    let hiddenReads = 0;
    const bounds = kept.getBoundingClientRect.bind(kept);
    const rects = kept.getClientRects.bind(kept);
    const boundsSpy = spyOn(kept, "getBoundingClientRect").mockImplementation(() => {
      if (shell.hasAttribute(OUTLINE_HIDDEN_ATTR)) hiddenReads++;
      return bounds();
    });
    const rectsSpy = spyOn(kept, "getClientRects").mockImplementation(() => {
      if (shell.hasAttribute(OUTLINE_HIDDEN_ATTR)) hiddenReads++;
      return rects();
    });
    const release = keepTheReadersPlace(page.drawn);
    try {
      kept.before(shell);
      shell.append(kept);
      shell.setAttribute(OUTLINE_HIDDEN_ATTR, "");
      if (trigger === "resize") page.resized();
      else page.scrollTo(1_250);
      expect(page.scrollY()).toBe(1_250);
      page.grow(0, 40);
      page.resized();
      expect(page.scrollY()).toBe(1_290);
      expect(hiddenReads).toBe(0);
    } finally {
      release();
      rectsSpy.mockRestore();
      boundsSpy.mockRestore();
    }
  });
}
