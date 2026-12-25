import { expect, type Locator } from "@playwright/test";

export async function expectTintedShadow(panel: Locator, token: string): Promise<void> {
  const marker = "rgb(17, 31, 79)";
  const [before, marked] = await panel.evaluate(
    (element, { marker, token }) => {
      if (!(element instanceof HTMLElement)) throw new Error("No panel to read");
      const initialStyle = element.getAttribute("style");
      const before = getComputedStyle(element).boxShadow;
      element.style.setProperty(token, marker);
      try {
        return [before, getComputedStyle(element).boxShadow];
      } finally {
        if (initialStyle === null) element.removeAttribute("style");
        else element.setAttribute("style", initialStyle);
      }
    },
    { marker, token }
  );
  expect(before, token).not.toBe("none");
  expect(before, token).not.toContain(marker);
  expect(marked, token).toContain(marker);
}
