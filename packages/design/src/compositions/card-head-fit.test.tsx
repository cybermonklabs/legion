import { expect, spyOn, test } from "bun:test";
import { render } from "@testing-library/react";
import { useFittedTitle } from "./card-head-fit";

const UNIT = 8;

function Title({ title }: { readonly title: string }) {
  const { ref, shown } = useFittedTitle(title, "keep");
  return <span ref={ref}>{shown}</span>;
}

function drawnIn(room: number, title: string): string {
  const canvas = spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation((() => ({
    font: "",
    measureText: (words: string) => ({ width: words.length * UNIT }),
  })) as unknown as HTMLCanvasElement["getContext"]);
  const box = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, room, 20)
  );
  try {
    const { container, unmount } = render(<Title title={title} />);
    const drawn = container.textContent ?? "";
    unmount();
    return drawn;
  } finally {
    canvas.mockRestore();
    box.mockRestore();
  }
}

test("a title whose first word does not fit is cut inside that word", () => {
  expect(drawnIn(10 * UNIT, "Supercalifragilistic expialidocious")).toBe("Supercali…");
  expect(drawnIn(10 * UNIT, "Supercalifragilisticexpialidocious")).toBe("Supercali…");
});

test("a word that fits is never cut, also beside a word that does not", () => {
  expect(drawnIn(12 * UNIT, "Lease supercalifragilistic")).toBe("Lease…");
  expect(drawnIn(14 * UNIT, "Lease log mirror")).toBe("Lease log…");
});

test("a cut inside a word keeps a surrogate pair whole", () => {
  expect(drawnIn(6 * UNIT, "😀".repeat(10))).toBe("😀😀…");
});

test("a cut inside a word keeps a letter and its combining mark together", () => {
  expect(drawnIn(6 * UNIT, "e\u0301".repeat(10))).toBe("e\u0301e\u0301…");
});
