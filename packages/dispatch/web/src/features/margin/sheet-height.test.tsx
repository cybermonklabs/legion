import { expect, spyOn, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { SheetHeightHeld, useHeldSentenceChange, useSheetHeight } from "./sheet-height";

function Card({ sentence }: { readonly sentence: boolean | undefined }): ReactNode {
  useHeldSentenceChange(sentence);
  return <button type="button">Reject</button>;
}

function Sheet({
  open = true,
  sentence,
  shown = true,
}: {
  readonly open?: boolean;
  readonly sentence: boolean | undefined;
  readonly shown?: boolean;
}): ReactNode {
  const sheet = useRef<HTMLElement>(null);
  const hold = useSheetHeight(sheet, { open, shown });
  return (
    <aside aria-label="Review panel" ref={sheet}>
      <SheetHeightHeld value={hold}>
        <Card sentence={sentence} />
      </SheetHeightHeld>
    </aside>
  );
}

const publishedHeight = () =>
  document.documentElement.style.getPropertyValue("--margin-sheet-height");

test("the open sheet keeps its height while a sentence comes or goes, until the reader's next press or its close", () => {
  const sizes = installResizeObserver();
  let height = 320.5;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, 390, height)
  );
  try {
    const { rerender } = render(<Sheet sentence />);
    const sheet = screen.getByRole("complementary");
    expect(sheet.style.height).toBe("");

    height = 360;
    rerender(<Sheet sentence={false} />);
    expect(sheet.style.height).toBe("320.5px");

    screen.getByRole("button").click();
    expect(sheet.style.height).toBe("");

    sizes.resize();
    height = 320.5;
    rerender(<Sheet sentence />);
    expect(sheet.style.height).toBe("360px");

    rerender(<Sheet open={false} sentence />);
    expect(sheet.style.height).toBe("");
    expect(publishedHeight()).toBe("360px");

    rerender(<Sheet open={false} sentence shown={false} />);
    expect(publishedHeight()).toBe("");
  } finally {
    boxes.mockRestore();
    sizes.restore();
  }
});

test("a decided suggestion gives its sentence's room back", () => {
  const { rerender } = render(<Sheet sentence />);
  rerender(<Sheet sentence={undefined} />);
  expect(screen.getByRole("complementary").style.height).toBe("");
});
