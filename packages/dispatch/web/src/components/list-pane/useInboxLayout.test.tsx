import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, useRef, useState } from "react";

import { useSearchFocusAcrossLayouts } from "./useInboxLayout";

function Page({ phonePage, stop }: { phonePage: boolean; stop?: boolean }): ReactNode {
  const search = useRef<HTMLInputElement>(null);
  const stopRef = useRef<HTMLButtonElement>(null);
  const [searching, setSearching] = useState(false);
  const before = useSearchFocusAcrossLayouts(
    phonePage,
    search,
    searching,
    setSearching,
    stop === undefined ? undefined : () => stopRef.current
  );
  return (
    <>
      {before}
      <button type="button">Elsewhere</button>
      {phonePage ? (
        searching ? (
          <input aria-label="Phone search" ref={search} />
        ) : null
      ) : (
        <input aria-label="Wide search" ref={search} />
      )}
      {stop === true ? (
        <button ref={stopRef} type="button">
          Stop
        </button>
      ) : null}
    </>
  );
}

test("the search box focused as the layout flips hands the focus to the new layout's box, opening the phone's search first", () => {
  const { rerender, unmount } = render(<Page phonePage={false} />);
  try {
    act(() => screen.getByRole("textbox", { name: "Wide search" }).focus());
    rerender(<Page phonePage />);
    const phone = screen.getByRole("textbox", { name: "Phone search" });
    const onPhone = document.activeElement === phone;
    rerender(<Page phonePage={false} />);
    expect({
      onPhone,
      onWide: document.activeElement === screen.getByRole("textbox", { name: "Wide search" }),
    }).toEqual({ onPhone: true, onWide: true });
  } finally {
    unmount();
  }
});

test("a focus outside the search box as the layout flips stays where it is and opens no phone search", () => {
  const { rerender, unmount } = render(<Page phonePage={false} />);
  try {
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    rerender(<Page phonePage />);
    expect({
      onElsewhere: document.activeElement === elsewhere,
      phoneSearch: screen.queryByRole("textbox", { name: "Phone search" }),
    }).toEqual({ onElsewhere: true, phoneSearch: null });
  } finally {
    unmount();
  }
});

test("the search box focused as the layout flips hands the focus to the new layout's stop once it is drawn", () => {
  const { rerender, unmount } = render(<Page phonePage={false} stop={false} />);
  try {
    act(() => screen.getByRole("textbox", { name: "Wide search" }).focus());
    rerender(<Page phonePage stop={false} />);
    const before = document.activeElement?.getAttribute("aria-label") ?? null;
    rerender(<Page phonePage stop />);
    expect({
      before,
      onStop: document.activeElement === screen.getByRole("button", { name: "Stop" }),
      phoneSearch: screen.queryByRole("textbox", { name: "Phone search" }),
    }).toEqual({ before: null, onStop: true, phoneSearch: null });
  } finally {
    unmount();
  }
});
