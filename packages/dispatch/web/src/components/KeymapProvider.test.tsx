import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";
import { useKeymap } from "../hooks/keymap";
import { KeymapProvider } from "./KeymapProvider";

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
