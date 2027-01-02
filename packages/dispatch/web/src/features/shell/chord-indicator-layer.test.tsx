import { afterEach, expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { KeymapProvider } from "../../components/KeymapProvider";
import { DIALOG_SCOPE, type KeymapScope, useKeymap } from "../../hooks/keymap";

afterEach(cleanup);

function ChordBound({ scope = "global" }: { scope?: KeymapScope }): ReactNode {
  useKeymap(scope, [
    {
      effect: "moves the reader",
      id: "go-inbox",
      keys: "g i",
      label: "Go to Inbox",
      run: () => {},
    },
  ]);
  return null;
}

function press(key: string, code: string): void {
  act(() => {
    document.body.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, code, key })
    );
  });
}

function layerOfTheIndicator(): string {
  press("g", "KeyG");
  const drawn = screen.getByTestId("chord-indicator").className;
  press("i", "KeyI");
  return drawn;
}

test("the chord indicator keeps its page layer while no dialog of the design package is open", () => {
  render(
    <KeymapProvider>
      <ChordBound />
    </KeymapProvider>
  );
  expect(layerOfTheIndicator()).toContain("z-40");
});

test("the chord indicator stands over an open dialog of the design package", () => {
  render(
    <KeymapProvider>
      <ChordBound scope={DIALOG_SCOPE} />
      <Dialog open>
        <DialogPopup aria-label="Inbox">
          <p>The drawer</p>
        </DialogPopup>
      </Dialog>
    </KeymapProvider>
  );
  const drawn = layerOfTheIndicator();
  expect(drawn).toContain("z-(--layer-popup-in-modal)");
  expect(drawn).not.toContain("z-40");
});
