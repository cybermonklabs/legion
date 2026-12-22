import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { KeymapProvider } from "./KeymapProvider";
import { useKeymap } from "./keymap";

/** Binds `$mod+k` in the commit that draws it, as the shell binds its search bar (`app.tsx`). */
function SearchBound({ onSearch }: { onSearch: () => void }): ReactNode {
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "search",
      inEditable: true,
      keys: "$mod+k",
      label: "Search and actions",
      run: onSearch,
    },
  ]);
  return null;
}

/** Presses Control+K on the page's body from a layout effect, which React runs after the layout
 *  effects of the tree before it in the same commit and before any passive effect of that commit:
 *  the key comes once the commit is laid out, as a key the reader presses straight after the
 *  shell's first paint does. */
function PressedOnceLaidOut(): ReactNode {
  useLayoutEffect(() => {
    document.body.dispatchEvent(
      new KeyboardEvent("keydown", {
        bubbles: true,
        cancelable: true,
        code: "KeyK",
        ctrlKey: true,
        key: "k",
      })
    );
  }, []);
  return null;
}

test("a key pressed once the shell's first commit is laid out, before its passive effects run, reaches its binding", () => {
  let searched = 0;
  const view = render(
    <>
      <KeymapProvider>
        <SearchBound
          onSearch={() => {
            searched += 1;
          }}
        />
      </KeymapProvider>
      <PressedOnceLaidOut />
    </>
  );
  try {
    expect(searched).toBe(1);
  } finally {
    view.unmount();
  }
});
