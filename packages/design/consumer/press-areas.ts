import { expect, type Locator } from "@playwright/test";

interface PressArea {
  readonly name: string;
  readonly left: number;
  readonly top: number;
  readonly right: number;
  readonly bottom: number;
  readonly answers: boolean;
}

function pressAreas(controls: Locator): Promise<PressArea[]> {
  return controls.evaluateAll((faces) =>
    faces.map((face) => {
      face.scrollIntoView({ block: "center" });
      const box = face.getBoundingClientRect();
      const before = getComputedStyle(face, "::before");
      const drawn = before.position === "absolute" && before.content !== "none";
      const across = drawn ? Math.max(box.width, Number.parseFloat(before.width)) : box.width;
      const down = drawn ? Math.max(box.height, Number.parseFloat(before.height)) : box.height;
      const x = box.left + box.width / 2;
      const y = box.top + box.height / 2;
      const answers = [-1, 1].every((side) => {
        const upright = document.elementFromPoint(x, y + side * (down / 2 - 1));
        const level = document.elementFromPoint(x + side * (across / 2 - 1), y);
        return face.contains(upright) && face.contains(level);
      });
      return {
        name: face.getAttribute("aria-label") ?? (face.textContent ?? "").trim(),
        left: x - across / 2 + window.scrollX,
        top: y - down / 2 + window.scrollY,
        right: x + across / 2 + window.scrollX,
        bottom: y + down / 2 + window.scrollY,
        answers,
      };
    })
  );
}

export async function expectPressAreas(controls: Locator, count: number): Promise<void> {
  const areas = await pressAreas(controls);
  expect(areas.length, "UNKNOWN: the controls of this row").toBe(count);
  expect(
    areas
      .filter(({ left, top, right, bottom }) => right - left < 44 || bottom - top < 44)
      .map(({ name, left, top, right, bottom }) => `${name}: ${right - left} by ${bottom - top}`),
    "press areas under 44 by 44 px"
  ).toEqual([]);
  expect(
    areas.filter(({ answers }) => !answers).map(({ name }) => name),
    "controls that do not answer at each side of their press area"
  ).toEqual([]);
  const shared: string[] = [];
  for (const [index, one] of areas.entries()) {
    for (const other of areas.slice(index + 1)) {
      const across = Math.min(one.right, other.right) - Math.max(one.left, other.left);
      const down = Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top);
      if (across > 0.5 && down > 0.5) shared.push(`${one.name} and ${other.name}`);
    }
  }
  expect(shared, "press areas that lie over each other").toEqual([]);
}
