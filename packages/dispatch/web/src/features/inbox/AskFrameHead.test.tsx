import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";

import { whoAmIQuery } from "../../api/queries";
import { SearchPalette } from "../search/SearchPalette";
import { KeymapProvider } from "../shell/KeymapProvider";
import { MOD_KEY_LABEL, useKeymap } from "../shell/keymap";
import { useDialog } from "../shell/useDialog";
import { AskMoreMenu } from "./AskFrameHead";
import { renderCard } from "./ask-card-fixture";

function CardWithDialogs() {
  const [search, setSearch] = useState(false);
  const [request, setRequest] = useState(false);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "search",
      keys: "$mod+k",
      label: "Search and actions",
      run: () => setSearch(true),
    },
  ]);
  const reason = useRef<HTMLTextAreaElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: reason,
    onClose: () => setRequest(false),
    open: request,
  });
  return (
    <>
      <article data-ask-card="ask-1">
        <AskMoreMenu
          label="Approve the plan?"
          namesQuestion={false}
          openPage="/issues/CORE-1/asks/ask-1"
          reference={undefined}
          sessionAuthor={undefined}
        />
        <button onClick={() => setRequest(true)} type="button">
          Request changes
        </button>
        {request ? (
          <div aria-label="Request changes" ref={dialog.containerRef} role="dialog">
            <textarea aria-label="Reason" ref={reason} />
          </div>
        ) : null}
      </article>
      <SearchPalette onClose={() => setSearch(false)} open={search} />
    </>
  );
}

function drawMenu() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const { view } = renderCard(
    <KeymapProvider>
      <CardWithDialogs />
    </KeymapProvider>,
    client
  );
  return { more: view.getByRole("button", { name: "More" }), user: userEvent.setup(), view };
}

test("opening Search from the keyboard closes the card head's More", async () => {
  const { more, user, view } = drawMenu();
  try {
    await user.click(more);
    expect(view.getByRole("menuitem", { name: "Open page" })).toBeVisible();
    const mod = MOD_KEY_LABEL === "⌘" ? "Meta" : "Control";
    await user.keyboard(`{${mod}>}k{/${mod}}`);
    expect(view.getByRole("dialog", { name: "Search" })).toBeVisible();
    expect(more).toHaveAttribute("aria-expanded", "false");
    await user.keyboard("{Escape}");
    expect(view.queryByRole("dialog", { name: "Search" })).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Escape closes the card's Request changes dialog without closing More", async () => {
  const { more, user, view } = drawMenu();
  try {
    await user.click(more);
    const request = view.getByRole("button", { name: "Request changes" });
    await user.tab();
    await user.tab();
    expect(request).toHaveFocus();
    await user.keyboard("{Enter}");
    const dialog = view.getByRole("dialog", { name: "Request changes" });
    expect(within(dialog).getByRole("textbox", { name: "Reason" })).toHaveFocus();
    expect(more).toHaveAttribute("aria-expanded", "true");

    await user.keyboard("{Escape}");
    expect(view.queryByRole("dialog", { name: "Request changes" })).toBeNull();
    expect(more).toHaveAttribute("aria-expanded", "true");
    expect(request).toHaveFocus();
  } finally {
    view.unmount();
  }
});
