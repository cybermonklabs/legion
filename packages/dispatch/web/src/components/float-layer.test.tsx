import { afterEach, expect, test } from "bun:test";
import { Dialog, DialogPopup, Popover, PopoverPopup } from "@legion/design/ui";
import { cleanup, render, screen } from "@testing-library/react";

import { floatLayer, openPackageDialog } from "./float-layer";

afterEach(cleanup);

function layersOver(words: string): string[] {
  const node = screen.getByText(words).firstChild;
  return (["selection", "define", "preview"] as const).map((part) => floatLayer(part, node));
}

const PAGE = ["z-[190]", "z-50", "z-[60]"];
const OVER_A_DIALOG = Array(3).fill("z-(--layer-popup-in-modal)");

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
  expect(layersOver("Words in the drawer")).toEqual(OVER_A_DIALOG);
  expect(layersOver("Words on the page")).toEqual(PAGE);
  expect(layersOver("Words in a hand-drawn dialog")).toEqual(PAGE);
});

test("a floating part opened from a panel over a package dialog stands above the dialog too, and one from a panel on the page does not", () => {
  render(
    <>
      <Popover open>
        <PopoverPopup aria-label="On the page">
          <p>Words in a page panel</p>
        </PopoverPopup>
      </Popover>
      <Dialog open>
        <DialogPopup aria-label="Inbox">
          <Popover open>
            <PopoverPopup aria-label="In the drawer">
              <p>Words in a drawer panel</p>
            </PopoverPopup>
          </Popover>
        </DialogPopup>
      </Dialog>
      <div data-anchored-panel="" style={{ zIndex: "var(--layer-popup-in-modal)" }}>
        <p>Words in an anchored panel over the drawer</p>
      </div>
      <div className={floatLayer("define", null)} data-define-popover="">
        <p>Words in a definition on the page</p>
      </div>
      <div className="z-(--layer-popup-in-modal)" data-define-popover="">
        <p>Words in a definition over the drawer</p>
      </div>
    </>
  );
  expect(screen.getByText("Words in a drawer panel").closest('[aria-modal="true"]')).toBeNull();
  expect(layersOver("Words in a drawer panel")).toEqual(OVER_A_DIALOG);
  expect(layersOver("Words in an anchored panel over the drawer")).toEqual(OVER_A_DIALOG);
  expect(layersOver("Words in a definition over the drawer")).toEqual(OVER_A_DIALOG);
  expect(layersOver("Words in a page panel")).toEqual(PAGE);
  expect(layersOver("Words in a definition on the page")).toEqual(PAGE);
});

test("a dialog of the design package that stays mounted while closed is not an open dialog", () => {
  render(
    <>
      <p>Words on the page</p>
      <Dialog open={false}>
        <DialogPopup aria-label="Rename" keepMounted>
          <p>Words in the closed dialog</p>
        </DialogPopup>
      </Dialog>
    </>
  );
  expect(document.querySelector('[aria-modal="true"]')).not.toBeNull();
  expect(openPackageDialog()).toBeNull();
  expect(layersOver("Words in the closed dialog")).toEqual(PAGE);
});
