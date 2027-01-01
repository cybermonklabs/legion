import { expect, spyOn, test } from "bun:test";
import type { GitHubAccountStatus } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { disarm } from "../../__tests__/armed-press";
import { holdNotifications } from "../../__tests__/commits";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { lateEndings } from "../../__tests__/late-endings";
import { ApiError, api } from "../../api/client";
import type { AuthenticatedUser } from "../../api/types";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { stoppedWriteNote } from "../writes/keyed-write";
import { GitHubAccountSection } from "./GitHubAccountSection";

const alice: AuthenticatedUser = {
  event_head: "0",
  kind: "user",
  login: "alice",
  principal_key: "principal-alice",
};

const connected: GitHubAccountStatus = {
  connection_generation: "1",
  github_login: "alice-gh",
  github_user_id: "42",
  state: "connected",
};

const unlinked: GitHubAccountStatus = {
  connection_generation: "2",
  github_login: null,
  github_user_id: null,
  state: "unlinked",
};

function renderSection(reread: Promise<GitHubAccountStatus>) {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue(alice);
  const getGitHubAccount = spyOn(api, "getGitHubAccount")
    .mockResolvedValueOnce(connected)
    .mockReturnValue(reread);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      {}
      <main>
        <GitHubAccountSection />
      </main>
    </QueryClientProvider>
  );
  return {
    done: () => {
      disarm();
      cleanup();
      queryClient.clear();
      whoAmI.mockRestore();
      getGitHubAccount.mockRestore();
    },
    getGitHubAccount,
  };
}

test("Disconnect GitHub hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const answer = Promise.withResolvers<GitHubAccountStatus>();
  const disconnect = spyOn(api, "disconnectGitHubAccount").mockReturnValue(answer.promise);
  const page = renderSection(new Promise(() => {}));
  try {
    const pressed = await screen.findByRole("button", { name: "Disconnect GitHub" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    expect(disconnect).toHaveBeenCalledTimes(1);
    await act(async () => answer.resolve(unlinked));
    expect(pressed).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Connect GitHub" }));
  } finally {
    page.done();
    stopFocusFixup();
    disconnect.mockRestore();
  }
});

test("Disconnect GitHub, held while its write is out, keeps the focus, and a second press sends nothing", async () => {
  const answer = Promise.withResolvers<GitHubAccountStatus>();
  const disconnect = spyOn(api, "disconnectGitHubAccount").mockReturnValue(answer.promise);
  const page = renderSection(new Promise(() => {}));
  try {
    const name = "Disconnect GitHub";
    const pressed = await screen.findByRole("button", { name });
    await pressHeld(userEvent.setup(), pressed, {
      name,
      sent: () => disconnect.mock.calls.length,
    });
    expect(pressed).toHaveAttribute("aria-busy", "true");
  } finally {
    await act(async () => answer.resolve(unlinked));
    page.done();
    disconnect.mockRestore();
  }
});

test("Disconnect GitHub answered KEY_COMMITTED hands the focus on once its re-read lands", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const answer = Promise.withResolvers<GitHubAccountStatus>();
  const read = Promise.withResolvers<GitHubAccountStatus>();
  const disconnect = spyOn(api, "disconnectGitHubAccount").mockReturnValue(answer.promise);
  const page = renderSection(read.promise);
  try {
    const pressed = await screen.findByRole("button", { name: "Disconnect GitHub" });
    const reads = page.getGitHubAccount.mock.calls.length;
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    expect(disconnect).toHaveBeenCalledTimes(1);
    const notices = holdNotifications();
    try {
      await act(async () =>
        answer.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "Already made" }))
      );
      expect(page.getGitHubAccount.mock.calls.length).toBeGreaterThan(reads);
    } finally {
      notices.tell();
    }
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(pressed);
    await act(async () => read.resolve(unlinked));
    expect(pressed).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Connect GitHub" }));
  } finally {
    page.done();
    stopFocusFixup();
    disconnect.mockRestore();
  }
});

test("the account that the page reads after a disconnect stands over the disconnect's own answer", async () => {
  const answer = Promise.withResolvers<GitHubAccountStatus>();
  const disconnect = spyOn(api, "disconnectGitHubAccount").mockReturnValue(answer.promise);
  const page = renderSection(Promise.resolve({ ...connected, github_login: "alice-since" }));
  try {
    await userEvent.setup().click(await screen.findByRole("button", { name: "Disconnect GitHub" }));
    await act(async () => answer.resolve(unlinked));
    expect(await screen.findByText("alice-since")).toBeInTheDocument();
  } finally {
    page.done();
    disconnect.mockRestore();
  }
});

test.each(lateEndings)(
  "a disconnect %s says so, and what pressing again does",
  async (_ending, { stopped }) => {
    const disconnect = spyOn(api, "disconnectGitHubAccount").mockRejectedValue(stopped);
    const page = renderSection(Promise.resolve(connected));
    try {
      await userEvent
        .setup()
        .click(await screen.findByRole("button", { name: "Disconnect GitHub" }));
      expect((await screen.findByRole("alert")).textContent).toBe(
        stoppedWriteNote("the disconnect", "made", {
          anew: "Pressing Disconnect GitHub again sends a new disconnect, so check first which account is connected now.",
          stopped,
        })
      );
    } finally {
      page.done();
      disconnect.mockRestore();
    }
  }
);

test.each(lateEndings)(
  "Disconnect GitHub %s reads the account again and hands the focus on once that read lands",
  async (_ending, { stopped }) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const answer = Promise.withResolvers<GitHubAccountStatus>();
    const disconnect = spyOn(api, "disconnectGitHubAccount").mockReturnValue(answer.promise);
    const page = renderSection(Promise.resolve(unlinked));
    try {
      const pressed = await screen.findByRole("button", { name: "Disconnect GitHub" });
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      expect(disconnect).toHaveBeenCalledTimes(1);
      await act(async () => answer.reject(stopped));
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(screen.queryByRole("button", { name: "Connect GitHub" }));
    } finally {
      page.done();
      stopFocusFixup();
      disconnect.mockRestore();
    }
  }
);
