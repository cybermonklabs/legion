import { expect, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { pressHeld, pressWithoutConnection } from "../__tests__/held-press";
import { ApiError, NetworkError, notOfferedYetError } from "../api/client";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { pressArmed } from "../lib/reader-press";
import { QueryError } from "./QueryError";

function Read({
  read,
  retry,
}: {
  read: () => Promise<string>;
  retry?: (() => void) | undefined;
}): ReactNode {
  const query = useQuery({ queryFn: read, queryKey: ["read"] });
  return query.isError ? (
    <QueryError
      error={query.error}
      message="References unavailable"
      onRetry={retry ?? (() => query.refetch())}
      retrying={query.isFetching}
    />
  ) : (
    <p>{query.data}</p>
  );
}

function renderRead(
  client: QueryClient,
  read: () => Promise<string>,
  retry?: () => void
): ReturnType<typeof render> {
  return render(
    <main>
      <button type="button">Back</button>
      <QueryClientProvider client={client}>
        <Read read={read} retry={retry} />
      </QueryClientProvider>
    </main>
  );
}

test("Retry keeps the focus while the read it sent is out, and a press then sends nothing", async () => {
  const held = Promise.withResolvers<string>();
  let reads = 0;
  const read = async (): Promise<string> => {
    reads += 1;
    if (reads === 1) return "One reference";
    if (reads === 2) throw new Error("The read failed.");
    return held.promise;
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderRead(client, read);
  try {
    await screen.findByText("One reference");
    await act(() => client.refetchQueries());
    const retry = await screen.findByRole("button", { name: "Retry" });
    await pressHeld(userEvent.setup(), retry, { name: "Retry", sent: () => reads - 2 });

    await act(async () => held.resolve("Two references"));
    expect(await screen.findByText("Two references")).toBeTruthy();
  } finally {
    view.unmount();
    client.clear();
  }
});

test("Retry says it is busy while the read it sent is out, and not once that read has failed again", async () => {
  const held = Promise.withResolvers<string>();
  let reads = 0;
  const read = async (): Promise<string> => {
    reads += 1;
    if (reads === 1) return "One reference";
    if (reads === 2) throw new Error("The read failed.");
    return held.promise;
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderRead(client, read);
  try {
    await screen.findByText("One reference");
    await act(() => client.refetchQueries());
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(retry).not.toHaveAttribute("aria-busy");
    await pressHeld(userEvent.setup(), retry, { name: "Retry", sent: () => reads - 2 });
    expect(retry).toHaveAttribute("aria-busy", "true");

    await act(async () => held.reject(new Error("The read failed again.")));
    await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
    expect(retry).not.toHaveAttribute("aria-busy");
  } finally {
    view.unmount();
    client.clear();
  }
});

test.each([1, 2])(
  "Retry pressed without a connection hands the focus on once the read has run, after %i presses",
  async (presses) => {
    let reads = 0;
    const read = async (): Promise<string> => {
      reads += 1;
      if (reads === 2) throw new Error("The read failed.");
      return reads === 1 ? "One reference" : "Two references";
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const stopFocusFixup = emulateChromiumFocusFixup();
    const view = renderRead(client, read);
    try {
      await screen.findByText("One reference");
      await act(() => client.refetchQueries());
      const retry = await screen.findByRole("button", { name: "Retry" });
      await pressWithoutConnection(userEvent.setup(), retry, "Retry", presses);
      expect(await screen.findByText("Two references")).toBeTruthy();
      expect(reads).toBe(3);
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
    } finally {
      disarm();
      view.unmount();
      stopFocusFixup();
      client.clear();
    }
  }
);

test("Retry of a first read that failed hands the focus on at the press, without a connection", async () => {
  const read = async (): Promise<string> => {
    throw new Error("The read failed.");
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const online = onlineManager.isOnline();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = renderRead(client, read);
  try {
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => {
      retry.focus();
      onlineManager.setOnline(false);
    });
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(client.getQueryState(["read"])?.fetchStatus).toBe("paused");
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
    expect(pressArmed()).toBe(false);
  } finally {
    disarm();
    view.unmount();
    client.clear();
    onlineManager.setOnline(online);
    stopFocusFixup();
  }
});

test("Retry hands the focus on once its read has run, when the connection goes during the read", async () => {
  const out = Promise.withResolvers<string>();
  let reads = 0;
  const read = async (): Promise<string> => {
    reads += 1;
    if (reads === 2) throw new Error("The read failed.");
    if (reads === 3) return out.promise;
    return reads === 1 ? "One reference" : "Two references";
  };
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: (_count, error) => error.name === "TypeError", retryDelay: 0 },
    },
  });
  const online = onlineManager.isOnline();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = renderRead(client, read);
  try {
    await screen.findByText("One reference");
    await act(() => client.refetchQueries());
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(retry).toHaveAttribute("aria-disabled", "true");

    act(() => onlineManager.setOnline(false));
    await act(async () => out.reject(new TypeError("Failed to fetch")));
    await afterFrameAndTasks();
    expect(client.getQueryState(["read"])?.fetchStatus).toBe("paused");
    expect(document.activeElement).toBe(retry);

    await act(async () => onlineManager.setOnline(true));
    expect(await screen.findByText("Two references")).toBeTruthy();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
  } finally {
    onlineManager.setOnline(online);
    disarm();
    view.unmount();
    stopFocusFixup();
    client.clear();
  }
});

test.each([
  "its read ends without an answer while the connection is gone",
  "its read is cancelled while it waits for the connection",
  "it sends no read",
] as const)("Retry lets go of its press when %s", async (ends) => {
  const out = Promise.withResolvers<string>();
  let reads = 0;
  const read = async (): Promise<string> => {
    reads += 1;
    if (reads === 2) throw new Error("The read failed.");
    return reads === 1 ? "One reference" : out.promise;
  };
  const client = new QueryClient({
    defaultOptions: { queries: { refetchOnReconnect: false, retry: false } },
  });
  const online = onlineManager.isOnline();
  const view = renderRead(client, read, ends === "it sends no read" ? () => undefined : undefined);
  try {
    await screen.findByText("One reference");
    await act(() => client.refetchQueries());
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    if (ends === "its read is cancelled while it waits for the connection") {
      act(() => onlineManager.setOnline(false));
    }
    await userEvent.setup().keyboard("{Enter}");
    if (ends !== "it sends no read") {
      await afterFrameAndTasks();
      expect(pressArmed()).toBe(true);
      act(() => onlineManager.setOnline(false));
      await act(async () => {
        if (reads === 3) out.reject(new Error("The connection is gone."));
        else await client.cancelQueries();
      });
    }
    await afterFrameAndTasks();
    await act(async () => onlineManager.setOnline(true));
    await afterFrameAndTasks();
    expect(retry).toBeInTheDocument();
    expect(retry).not.toHaveAttribute("aria-disabled");
    expect(pressArmed()).toBe(false);
  } finally {
    onlineManager.setOnline(online);
    disarm();
    view.unmount();
    client.clear();
  }
});

function RetryPage({ answer }: { answer?: Promise<void> }): ReactNode {
  const [retrying, setRetrying] = useState(false);
  const [failed, setFailed] = useState(true);
  return (
    <main>
      <button type="button">Back</button>
      {failed ? (
        <QueryError
          message="References unavailable"
          onRetry={() => {
            if (answer === undefined) {
              setFailed(false);
              return;
            }
            setRetrying(true);
            void answer.then(() => {
              setRetrying(false);
              setFailed(false);
            });
          }}
          retrying={retrying}
        />
      ) : null}
    </main>
  );
}

test.each([
  ["Retry hands the focus on when its press takes the error away", "at press"],
  ["Retry hands the focus on when the landing takes the error away", "at answer"],
] as const)("%s", async (_name, clears) => {
  const answer = clears === "at answer" ? Promise.withResolvers<void>() : undefined;
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<RetryPage answer={answer?.promise} />);
  try {
    const back = screen.getByRole("button", { name: "Back" });
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    if (answer !== undefined) {
      await afterFrameAndTasks();
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expect(document.activeElement).toBe(retry);
      await act(async () => answer.resolve());
    }
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(back);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

const answers: readonly (readonly [what: string, error: unknown, offered: boolean])[] = [
  ["no answer", new NetworkError("/api/v1/issues/CORE-1", new Error("lost")), true],
  ["a failure the caller does not name", undefined, true],
  ["the 404 of a route that a release still brings", notOfferedYetError(), true],
  ...[401, 408, 429, 500, 502, 503, 504].map(
    (status) => [`a ${status}`, new ApiError(status, { error: "no" }), true] as const
  ),
  ...[400, 403, 404, 409, 410, 422].map(
    (status) => [`a ${status}`, new ApiError(status, { error: "no" }), false] as const
  ),
];

test.each(answers)("after %s the line says so, and offers Retry where it can help", (...row) => {
  const [, error, offered] = row;
  const view = render(
    <QueryError error={error} message="References unavailable" onRetry={() => undefined}>
      <button type="button">Discard</button>
    </QueryError>
  );
  try {
    expect(screen.getByRole("alert")).toHaveTextContent("References unavailable");
    expect(screen.queryAllByRole("button").map((button) => button.textContent)).toEqual(
      offered ? ["Retry", "Discard"] : ["Discard"]
    );
  } finally {
    view.unmount();
  }
});

test("Retry stays away while a refused read is sent again, and comes with an answer it can help", () => {
  const line = (error: unknown, retrying: boolean): ReactNode => (
    <QueryError
      error={error}
      message="References unavailable"
      onRetry={() => undefined}
      retrying={retrying}
    />
  );
  const view = render(line(new ApiError(404, { error: "no" }), false));
  const retry = () => screen.queryByRole("button", { name: "Retry" });
  try {
    expect(retry()).toBeNull();
    view.rerender(line(null, true));
    expect(retry()).toBeNull();
    view.rerender(line(new ApiError(503, { error: "no" }), false));
    expect(retry()).not.toBeNull();
    view.rerender(line(null, true));
    expect(retry()).toHaveAttribute("aria-disabled", "true");
  } finally {
    view.unmount();
  }
});

test("Retry hands the focus on when the read it sent is refused", async () => {
  let reads = 0;
  const read = async (): Promise<string> => {
    reads += 1;
    if (reads === 1) return "One reference";
    throw new ApiError(reads === 2 ? 503 : 404, { error: "no" });
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = renderRead(client, read);
  try {
    await screen.findByText("One reference");
    await act(() => client.refetchQueries());
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(reads).toBe(3);
    expect(screen.getByRole("alert")).toHaveTextContent("References unavailable");
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
    client.clear();
  }
});

test.each([
  ["the app", "app", "text-danger", "line"],
  ["the new issue page", "page", "text-page-failed", "words"],
] as const)(
  "on %s the line has one alert, its own colour and the shared text button",
  (_, surface, colour, speaks) => {
    const line = <QueryError message="Not read." onRetry={() => undefined} />;
    const view = render(surface === "page" ? <NoTooltips>{line}</NoTooltips> : line);
    const retry = screen.getByRole("button", { name: "Retry" });
    const alert = screen.getByRole("alert");
    expect(alert).toHaveClass(colour);
    expect(alert.contains(retry)).toBe(speaks === "line");
    expect(screen.getByText("Not read.").closest("[role=alert]")).toBe(alert);
    expect(retry).toHaveAttribute("data-design-focus");
    expect(retry.getAttribute("data-palette")).toBe(surface === "page" ? "page" : null);
    expect(retry.className).not.toMatch(/\bborder\b/);
    view.unmount();
  }
);

test("on the new issue page a failure of its own number is said again, and Retry stays the same button", () => {
  const line = (failure: number) => (
    <NoTooltips>
      <QueryError failure={failure} message="Not read." onRetry={() => undefined} />
    </NoTooltips>
  );
  const view = render(line(1));
  const [words, retry] = [screen.getByRole("alert"), screen.getByRole("button")];
  view.rerender(line(1));
  expect(screen.getByRole("alert")).toBe(words);
  view.rerender(line(2));
  expect(screen.getByRole("alert")).not.toBe(words);
  expect(screen.getByRole("button")).toBe(retry);
  view.unmount();
});

test("a Retry that a caller holds back says why and sends nothing", async () => {
  let sent = 0;
  const view = render(
    <QueryError message="Not saved." onRetry={() => (sent += 1)} refused="Another save is out." />
  );
  const retry = screen.getByRole("button", { name: "Retry" });
  expect(retry).toHaveAttribute("aria-disabled", "true");
  expect(retry).toHaveAccessibleDescription("Another save is out.");
  await userEvent.setup().click(retry);
  expect(sent).toBe(0);
  view.unmount();
});
