import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { disarm } from "../../__tests__/armed-press";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { NoTooltips } from "../issue-page/NoTooltips";
import { KeptWriteNotice } from "./KeptWriteNotice";
import { DISCARD_LABEL } from "./write-words";

function KeptReply({ onDiscard }: { readonly onDiscard: () => void }): ReactNode {
  const [kept, setKept] = useState(true);
  return (
    <main>
      <button type="button">Back</button>
      {kept ? (
        <KeptWriteNotice
          message="Your reply may not have been saved."
          onDiscard={() => {
            onDiscard();
            setKept(false);
          }}
        />
      ) : null}
    </main>
  );
}

test.each([
  ["the new issue page", true, "page"],
  ["another page", false, null],
] as const)(
  "on %s Discard drops the kept write once and hands the focus on as its notice goes",
  async (_, newPage, palette) => {
    let discards = 0;
    const reply = <KeptReply onDiscard={() => (discards += 1)} />;
    const stopFocusFixup = emulateChromiumFocusFixup();
    const view = render(newPage ? <NoTooltips>{reply}</NoTooltips> : reply);
    try {
      const discard = screen.getByRole("button", { name: DISCARD_LABEL });
      expect(discard.getAttribute("data-palette")).toBe(palette);
      expect(discard).not.toHaveAttribute("aria-disabled");
      act(() => discard.focus());
      await userEvent.setup().keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(discards).toBe(1);
      expect(discard).not.toBeInTheDocument();
      expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
    } finally {
      disarm();
      view.unmount();
      stopFocusFixup();
    }
  }
);
