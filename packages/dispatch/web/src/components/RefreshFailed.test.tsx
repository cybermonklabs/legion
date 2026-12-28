import { expect, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { pressHeld } from "../__tests__/held-press";
import { usePageReads } from "../api/page-error";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { RefreshFailed } from "./RefreshFailed";

const LINE = "Could not refresh this page. Showing what was last loaded.";

function Page({ notes, page }: Record<"notes" | "page", () => Promise<string>>): ReactNode {
  const pageRead = useQuery({ queryFn: page, queryKey: ["page"] });
  const notesRead = useQuery({ queryFn: notes, queryKey: ["notes"] });
  return (
    <main>
      <button type="button">Pin</button>
      <RefreshFailed
        reads={usePageReads([["page"], ["notes"]], [pageRead, notesRead])}
        what="this page"
      />
      <p>{pageRead.data}</p>
    </main>
  );
}

async function openPage() {
  const reads = { notes: 0, page: 0 };
  let answer = Promise.resolve("Loaded");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(
    <QueryClientProvider client={client}>
      <Page
        notes={async () => {
          reads.notes += 1;
          return "Notes";
        }}
        page={() => {
          reads.page += 1;
          return answer;
        }}
      />
    </QueryClientProvider>
  );
  await screen.findByText("Loaded");
  return {
    answerWith: (next: Promise<string>) => {
      next.catch(() => undefined);
      answer = next;
    },
    close: () => {
      disarm();
      view.unmount();
      client.clear();
      stopFocusFixup();
    },
    readAgain: async () => {
      await act(() => client.refetchQueries({ queryKey: ["page"] }));
      await afterFrameAndTasks();
    },
    reads,
  };
}

test("the line comes with a failed read, takes no focus, and goes with the next that succeeds", async () => {
  const page = await openPage();
  try {
    const pin = screen.getByRole("button", { name: "Pin" });
    act(() => pin.focus());
    expect(screen.queryByRole("alert")).toBeNull();

    page.answerWith(Promise.reject(new Error("down")));
    await page.readAgain();
    expect(within(screen.getByRole("alert")).getByText(LINE)).toBeInTheDocument();
    expect(screen.getByText("Loaded")).toBeInTheDocument();
    expect(pin).toHaveFocus();

    page.answerWith(Promise.resolve("Loaded again"));
    await page.readAgain();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(pin).toHaveFocus();
  } finally {
    page.close();
  }
});

test("Retry reads what failed again, and keeps the focus when that fails too", async () => {
  const page = await openPage();
  try {
    page.answerWith(Promise.reject(new Error("down")));
    await page.readAgain();
    const again = Promise.withResolvers<string>();
    page.answerWith(again.promise);
    const before = { ...page.reads };
    const retry = screen.getByRole("button", { name: "Retry" });
    await pressHeld(userEvent.setup(), retry, {
      name: "Retry",
      sent: () => page.reads.page - before.page,
    });
    expect(retry).toHaveTextContent("Retrying…");
    expect(page.reads.notes).toBe(before.notes);

    await act(async () => again.reject(new Error("down again")));
    await afterFrameAndTasks();
    expect(retry).toHaveFocus();
    expect(retry).not.toHaveAttribute("aria-disabled");
  } finally {
    page.close();
  }
});

test("Retry pressed with no network is held until the read it paused has run", async () => {
  const page = await openPage();
  const online = onlineManager.isOnline();
  const user = userEvent.setup();
  try {
    page.answerWith(Promise.reject(new Error("down")));
    await page.readAgain();
    const { page: before } = page.reads;
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    act(() => onlineManager.setOnline(false));
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(retry).toHaveTextContent("Retrying…");
    expect(retry).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(page.reads.page).toBe(before);

    page.answerWith(Promise.reject(new Error("down again")));
    act(() => onlineManager.setOnline(true));
    await waitFor(() => expect(page.reads.page).toBe(before + 1));
    await waitFor(() => expect(retry).toHaveTextContent("Retry"));
    await afterFrameAndTasks();
    expect(retry).not.toHaveAttribute("aria-disabled");
    expect(retry).toHaveFocus();
  } finally {
    onlineManager.setOnline(online);
    page.close();
  }
});

test("Retry hands the focus to a control that stays when its read succeeds", async () => {
  const page = await openPage();
  try {
    page.answerWith(Promise.reject(new Error("down")));
    await page.readAgain();
    const again = Promise.withResolvers<string>();
    page.answerWith(again.promise);
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(retry).toHaveFocus();

    await act(async () => again.resolve("Loaded again"));
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Pin" })).toHaveFocus();
  } finally {
    page.close();
  }
});
