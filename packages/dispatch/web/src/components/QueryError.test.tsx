import { expect, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { onFakeClock, tick } from "../__tests__/fake-clock";
import { afterFrameAndTasks } from "../__tests__/frames";
import { pressHeld, pressWithoutConnection } from "../__tests__/held-press";
import { userOnFakeClock } from "../__tests__/user";
import { AGENT_LIST_REFILLING, ApiError } from "../api/client";
import { readFailed } from "../api/page-error";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { DetailsErrorLine } from "../features/issue-page/details-error";
import { FRAME_WAIT_MS } from "./after-components";
import { ACTION_BOUND_MS, pressArmed } from "./focus-place";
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
      message="References unavailable"
      onRetry={retry ?? (() => void query.refetch())}
      reads={[query]}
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
  ["its read ends without an answer while the connection is gone", ACTION_BOUND_MS],
  ["its read is cancelled while it waits for the connection", ACTION_BOUND_MS],
  ["it sends no read", FRAME_WAIT_MS],
] as const)("Retry lets go of its press when %s, within %i ms", async (ends, bound) => {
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
  await onFakeClock(async () => {
    const view = renderRead(
      client,
      read,
      ends === "it sends no read" ? () => undefined : undefined
    );
    try {
      await tick(10);
      expect(screen.getByText("One reference")).toBeInTheDocument();
      await act(() => client.refetchQueries());
      await tick(10);
      const retry = screen.getByRole("button", { name: "Retry" });
      act(() => retry.focus());
      if (ends === "its read is cancelled while it waits for the connection") {
        act(() => onlineManager.setOnline(false));
      }
      await userOnFakeClock().keyboard("{Enter}");
      if (ends !== "it sends no read") {
        await tick(ACTION_BOUND_MS);
        expect(pressArmed()).toBe(true);
        act(() => onlineManager.setOnline(false));
        await act(async () => {
          if (reads === 3) out.reject(new Error("The connection is gone."));
          else await client.cancelQueries();
        });
      }
      await tick(bound / 2);
      await act(async () => onlineManager.setOnline(true));
      expect(retry).toBeInTheDocument();
      expect(retry).not.toHaveAttribute("aria-disabled");
      expect(pressArmed()).toBe(true);
      await tick(bound / 2 + FRAME_WAIT_MS);
      expect(retry).toBeInTheDocument();
      expect(pressArmed()).toBe(false);
    } finally {
      onlineManager.setOnline(online);
      disarm();
      view.unmount();
      client.clear();
    }
  });
});

function RetryPage({
  answer,
  final = false,
}: {
  answer?: Promise<void> | undefined;
  final?: boolean;
}): ReactNode {
  const [retrying, setRetrying] = useState(false);
  const [failed, setFailed] = useState(true);
  const [ended, setEnded] = useState(false);
  const again = () => {
    if (answer === undefined) {
      setFailed(false);
      return;
    }
    setRetrying(true);
    void answer.then(() => {
      setRetrying(false);
      if (final) setEnded(true);
      else setFailed(false);
    });
  };
  return (
    <main>
      <button type="button">Back</button>
      {failed ? (
        <QueryError
          message="References unavailable"
          onRetry={ended ? undefined : again}
          retrying={retrying}
        />
      ) : null}
    </main>
  );
}

test.each([
  ["Retry hands the focus on when its press takes the error away", "at press"],
  ["Retry hands the focus on when the landing takes the error away", "at answer"],
  ["Retry hands the focus on when its answer leaves the line without a Retry", "at a final answer"],
] as const)("%s", async (_name, clears) => {
  const answer = clears === "at press" ? undefined : Promise.withResolvers<void>();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(
    <RetryPage answer={answer?.promise} final={clears === "at a final answer"} />
  );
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

function ReadBelowWrite({ deleteAgain }: { deleteAgain: () => void }): ReactNode {
  const [error, setError] = useState<Error | null>(new Error("down"));
  return (
    <main>
      <button type="button">Back</button>
      <QueryError
        message="Dispatch did not say whether the source was deleted."
        onRetry={deleteAgain}
        retryLabel="Delete again"
      />
      {error === null ? null : (
        <QueryError
          message="Could not load the sources."
          onRetry={() => setError(null)}
          reads={[{ error, fetchStatus: "idle" }]}
        />
      )}
    </main>
  );
}

test("a read's Retry that goes hands the focus past the Retry of a write, which sends at the next key", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  let sent = 0;
  const view = render(<ReadBelowWrite deleteAgain={() => (sent += 1)} />);
  try {
    const user = userEvent.setup();
    act(() => screen.getByRole("button", { name: "Retry" }).focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Back" })).toHaveFocus();
    await user.keyboard(" ");
    expect(sent).toBe(0);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

test.each([
  ["QueryError", QueryError],
  ["DetailsErrorLine", DetailsErrorLine],
])(
  "%s says that the agent list is refilling also while its Retry reads again",
  async (_name, Line) => {
    const second = Promise.withResolvers<string>();
    let reads = 0;
    const read = (): Promise<string> => {
      reads += 1;
      if (reads > 1) return second.promise;
      return Promise.reject(
        new ApiError(503, { code: "ENVOY_REFILLING", error: AGENT_LIST_REFILLING })
      );
    };
    function Subscribers(): ReactNode {
      const query = useQuery({ queryFn: read, queryKey: ["subscribers"] });
      if (!readFailed(query)) return <p>{query.data}</p>;
      const { error, refetch } = query;
      const again = Line === QueryError ? { reads: [query] } : { retrying: query.isFetching };
      return <Line {...again} error={error} message="Unreachable" onRetry={() => void refetch()} />;
    }
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        <Subscribers />
      </QueryClientProvider>
    );
    try {
      await userEvent.setup().click(await screen.findByRole("button", { name: "Retry" }));
      await screen.findByRole("button", { name: "Retrying…" });
      expect(screen.getByTestId("agent-list-refilling")).toHaveTextContent(AGENT_LIST_REFILLING);
      expect(screen.queryByText("Unreachable")).toBeNull();
      await act(async () => second.resolve("Two agents"));
      expect(await screen.findByText("Two agents")).toBeTruthy();
    } finally {
      disarm();
      view.unmount();
      client.clear();
    }
  }
);
