import { expect, spyOn, test } from "bun:test";
import type { GitHubAccountStatus } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { disarm } from "../../__tests__/armed-press";
import { holdNotifications } from "../../__tests__/commits";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, pressHeld } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer } from "../../__tests__/kept-page";
import { lateEndings } from "../../__tests__/late-endings";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { AuthenticatedUser } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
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

function renderSection(
  reread: Promise<GitHubAccountStatus>,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue(alice);
  const getGitHubAccount = spyOn(api, "getGitHubAccount")
    .mockResolvedValueOnce(connected)
    .mockReturnValue(reread);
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

test("Disconnect GitHub, held while its write is out, keeps the focus, a second press sends nothing, and it says so until the refusal", async () => {
  const answer = Promise.withResolvers<GitHubAccountStatus>();
  const disconnect = spyOn(api, "disconnectGitHubAccount").mockReturnValue(answer.promise);
  const page = renderSection(new Promise(() => {}));
  try {
    const name = "Disconnect GitHub";
    const pressed = await screen.findByRole("button", { name });
    await pressHeld(userEvent.setup(), pressed, {
      busy: { words: "Disconnecting GitHub…" },
      name,
      sent: () => disconnect.mock.calls.length,
    });
    expect(pressed).toHaveAttribute("aria-busy", "true");

    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
    await waitFor(() => expect(pressed).not.toHaveAttribute("aria-disabled"));
    expectWords(pressed, { words: name });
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

test("Disconnect GitHub keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const answer = Promise.withResolvers<GitHubAccountStatus>();
  const read = Promise.withResolvers<GitHubAccountStatus>();
  const disconnect = spyOn(api, "disconnectGitHubAccount").mockReturnValue(answer.promise);
  const page = renderSection(read.promise);
  try {
    const pressed = await screen.findByRole("button", { name: "Disconnect GitHub" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    expect(disconnect).toHaveBeenCalledTimes(1);
    await act(async () => answer.reject(new SendStoppedError()));
    await waitFor(() => expect(page.getGitHubAccount).toHaveBeenCalledTimes(2));
    await act(async () => read.reject(noAnswer()));
    await screen.findByText("Could not refresh the GitHub account. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("the GitHub account", pressed, "Disconnect GitHub");
    expect(screen.getByText("alice-gh")).toBeInTheDocument();
  } finally {
    page.done();
    stopFocusFixup();
    disconnect.mockRestore();
  }
});

test.each([
  [
    "answered that it was made before",
    403,
    new ApiError(409, { code: "KEY_COMMITTED", error: "Already made" }),
  ],
  ["that may have been made", 404, new SendStoppedError()],
  ["answered while an earlier read is out", 403, unlinked],
] as const)(
  "Disconnect GitHub %s hands the focus to the error's place when Dispatch answers the read after it with %i",
  async (_end, status, end) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const answer = Promise.withResolvers<GitHubAccountStatus>();
    const read = Promise.withResolvers<GitHubAccountStatus>();
    const disconnect = spyOn(api, "disconnectGitHubAccount").mockReturnValue(answer.promise);
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const page = renderSection(read.promise, client);
    try {
      const pressed = await screen.findByRole("button", { name: "Disconnect GitHub" });
      if (!(end instanceof Error)) {
        await act(async () => {
          void client.invalidateQueries({ queryKey: ["github-account"] });
        });
        expect(page.getGitHubAccount).toHaveBeenCalledTimes(2);
      }
      const reads = page.getGitHubAccount.mock.calls.length;
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      expect(disconnect).toHaveBeenCalledTimes(1);
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => {
        if (end instanceof Error) answer.reject(end);
        else answer.resolve(end);
      });
      await waitFor(() => expect(page.getGitHubAccount).toHaveBeenCalledTimes(reads + 1));
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => read.reject(new ApiError(status, { error: "This is not yours" })));
      await screen.findByText("This is not yours");
      await afterFrameAndTasks();
      expectReplaced("This is not yours");
    } finally {
      page.done();
      stopFocusFixup();
      disconnect.mockRestore();
    }
  }
);

test("Retry of the GitHub account pressed twice hands the focus to its section, and the second Enter disconnects nothing", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const disconnect = spyOn(api, "disconnectGitHubAccount").mockResolvedValue(unlinked);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = renderSection(Promise.resolve(connected), client);
  page.getGitHubAccount.mockReset().mockRejectedValueOnce(noAnswer()).mockResolvedValue(connected);
  try {
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await screen.findByRole("button", { name: "Disconnect GitHub" });
    await afterFrameAndTasks();
    expect(screen.getByRole("region", { name: "GitHub account" })).toHaveFocus();
    await user.keyboard("{Enter} ");
    expect(disconnect).not.toHaveBeenCalled();
    await user.tab();
    expect(screen.getByRole("button", { name: "Disconnect GitHub" })).toHaveFocus();
  } finally {
    page.done();
    stopFocusFixup();
    disconnect.mockRestore();
  }
});
