import { afterEach, expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { useColumnEdges, useColumnSide, useFloatEdges } from "./useColumnEdges";

const WIDTH = 1280;
const GUTTER = 24;

interface Place {
  readonly left: number;
  readonly right: number;
}

function placed(element: HTMLElement | null, { left, right }: Place): void {
  if (element === null) return;
  const width = right - left;
  element.getBoundingClientRect = () =>
    ({ bottom: 900, height: 900, left, right, top: 0, width, x: left, y: 0 }) as DOMRect;
  Object.defineProperty(element, "clientLeft", { configurable: true, value: 0 });
  Object.defineProperty(element, "clientWidth", { configurable: true, value: width });
}

function Side({ place }: { place: Place }): ReactNode {
  const box = useRef<HTMLDivElement | null>(null);
  useColumnSide(box, true);
  return (
    <div
      ref={(element) => {
        placed(element, place);
        box.current = element;
      }}
    />
  );
}

function Column({ sides }: { sides: readonly Place[] }): ReactNode {
  const main = useRef<HTMLDivElement | null>(null);
  const float = useRef<HTMLDivElement | null>(null);
  useColumnEdges(main, true);
  useFloatEdges(float);
  return (
    <>
      {sides.map((place) => (
        <Side key={`${place.left}-${place.right}`} place={place} />
      ))}
      <div
        ref={(element) => {
          placed(element, { left: 0, right: WIDTH });
          main.current = element;
        }}
        style={{ paddingLeft: `${GUTTER}px`, paddingRight: `${GUTTER}px` }}
      />
      <div data-testid="float" ref={float} />
    </>
  );
}

function edgesOf(sides: readonly Place[]): Record<string, string> {
  const view = render(<Column sides={sides} />);
  const float = view.getByTestId("float");
  const edges = Object.fromEntries(
    ["--column-start", "--column-end", "--page-start", "--page-end"].map((property) => [
      property,
      float.style.getPropertyValue(property),
    ])
  );
  view.unmount();
  return edges;
}

Object.defineProperty(document.documentElement, "clientWidth", {
  configurable: true,
  value: WIDTH,
});
document.documentElement.style.fontSize = "16px";

afterEach(() => {
  document.body.replaceChildren();
});

test("with no side the floats keep to the column and the page's own edges", () => {
  expect(edgesOf([])).toEqual({
    "--column-end": `${GUTTER}px`,
    "--column-start": `${GUTTER}px`,
    "--page-end": "0px",
    "--page-start": "0px",
  });
});

test("the icon rail at the window's left edge moves the floats' start past it and its gutter", () => {
  expect(edgesOf([{ left: 0, right: 56 }])).toEqual({
    "--column-end": `${GUTTER}px`,
    "--column-start": `${56 + GUTTER}px`,
    "--page-end": "0px",
    "--page-start": "56px",
  });
});

test("a sheet over the whole width, as Details on a phone, moves no edge", () => {
  expect(edgesOf([{ left: 0, right: WIDTH }])).toEqual({
    "--column-end": `${GUTTER}px`,
    "--column-start": `${GUTTER}px`,
    "--page-end": "0px",
    "--page-start": "0px",
  });
});

test("Details docked inside the page's gutter keeps the floats clear of it from the window's edge to its inner side", () => {
  const details = { left: 816, right: WIDTH - GUTTER };
  expect(edgesOf([{ left: 0, right: 56 }, details])).toEqual({
    "--column-end": `${WIDTH - details.left + GUTTER}px`,
    "--column-start": `${56 + GUTTER}px`,
    "--page-end": `${WIDTH - details.left}px`,
    "--page-start": "56px",
  });
});
