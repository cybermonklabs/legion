import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { PinButton, PinIcon } from "./PinButton";

const tokens = (element: Element | null) => (element?.getAttribute("class") ?? "").split(/\s+/u);

// A surface whose design draws the toggle takes the design language's one control height; every
// other surface keeps `main`'s box, the 44 px target that shrinks to 32 px on a desktop.
test("the pin toggle takes the design's control height only where its host asks for it", () => {
  const view = render(
    <>
      <PinButton design label="Pin CORE-1" onClick={() => undefined} pinned={false} />
      <PinButton label="Pin CORE-2" onClick={() => undefined} pinned={false} />
    </>
  );
  try {
    const design = screen.getByRole("button", { name: "Pin CORE-1" });
    const plain = screen.getByRole("button", { name: "Pin CORE-2" });
    expect(tokens(design)).toEqual(
      expect.arrayContaining(["ds-control", "h-7", "w-7", "max-md:h-9", "max-md:w-9"])
    );
    expect(tokens(design)).not.toContain("min-h-11");
    expect(tokens(plain)).toEqual(expect.arrayContaining(["min-h-11", "min-w-11", "md:min-h-8"]));
    expect(tokens(plain)).not.toContain("ds-control");
  } finally {
    view.unmount();
  }
});

test("the pin glyph fills once pinned and takes its host's classes", () => {
  const view = render(
    <>
      <PinIcon className="max-md:hidden" pinned />
      <PinIcon pinned={false} />
    </>
  );
  try {
    const [pinned, unpinned] = Array.from(view.container.querySelectorAll("svg"));
    expect(pinned?.getAttribute("class")).toContain("max-md:hidden");
    expect(pinned?.querySelector("path")?.getAttribute("fill")).toBe("currentColor");
    expect(unpinned?.querySelector("path")?.getAttribute("fill")).toBe("none");
  } finally {
    view.unmount();
  }
});
