import { expect, type Locator } from "@playwright/test";

export async function expectTintedShadow(panel: Locator, token: string): Promise<void> {
  const marker = "rgb(17, 31, 79)";
  const [before, marked, tintAlpha] = await panel.evaluate(
    (element, { marker, token }) => {
      if (!(element instanceof HTMLElement)) throw new Error("No panel to read");
      const canvas = document.createElement("canvas");
      canvas.width = 1;
      canvas.height = 1;
      const paint = canvas.getContext("2d", { willReadFrequently: true });
      if (paint === null) throw new Error("No 2D canvas to read the tint");
      paint.fillStyle = "transparent";
      paint.fillStyle = getComputedStyle(element).getPropertyValue(token).trim();
      paint.fillRect(0, 0, 1, 1);
      const tintAlpha = paint.getImageData(0, 0, 1, 1).data[3] ?? 0;
      const initialStyle = element.getAttribute("style");
      const before = getComputedStyle(element).boxShadow;
      element.style.setProperty(token, marker);
      try {
        return [before, getComputedStyle(element).boxShadow, tintAlpha] as const;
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
  expect(tintAlpha, `${token} paints no visible shadow`).toBeGreaterThan(0);
}
