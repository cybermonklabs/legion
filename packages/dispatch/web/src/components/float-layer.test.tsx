import { expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { render, screen } from "@testing-library/react";

import { floatLayer } from "./float-layer";

test("a floating part stands above a design package dialog it opens from, and keeps its page layer elsewhere", () => {
  render(
    <>
      <p>Words on the page</p>
      <div aria-modal="true" role="dialog">
        <p>Words in a hand-drawn dialog</p>
      </div>
      <Dialog open>
        <DialogPopup aria-label="Inbox">
          <p>Words in the drawer</p>
        </DialogPopup>
      </Dialog>
    </>
  );
  const inDrawer = screen.getByText("Words in the drawer").firstChild;
  const onPage = screen.getByText("Words on the page").firstChild;
  const inHandDrawn = screen.getByText("Words in a hand-drawn dialog");
  expect(
    (["selection", "define", "preview"] as const).map((part) => [
      floatLayer(part, inDrawer),
      floatLayer(part, onPage),
      floatLayer(part, inHandDrawn),
    ])
  ).toEqual([
    ["z-(--layer-popup-in-modal)", "z-[190]", "z-[190]"],
    ["z-(--layer-popup-in-modal)", "z-50", "z-50"],
    ["z-(--layer-popup-in-modal)", "z-[60]", "z-[60]"],
  ]);
});
