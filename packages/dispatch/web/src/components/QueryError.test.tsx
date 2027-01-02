import { expect, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { onFakeClock, tick } from "../__tests__/fake-clock";
import { afterFrameAndTasks } from "../__tests__/frames";
import { expectWords, pressHeld, pressWithoutConnection } from "../__tests__/held-press";
import { userOnFakeClock } from "../__tests__/user";
import { AGENT_LIST_REFILLING, ApiError, NetworkError, notOfferedYetError } from "../api/client";
import { readFailed } from "../api/page-error";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
<<<<<<< db616a0bcd0d98aaca3948d8afaca4383c175885
import { DetailsErrorLine } from "../features/issue-page/details-error";
import { FRAME_WAIT_MS } from "./after-components";
import { ACTION_BOUND_MS, pressArmed } from "./focus-place";
=======
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { pressArmed } from "./focus-place";
>>>>>>> 1e738c0c6c4c3f242c259d56a37a986543453c16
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
  onSend,
}: {
  answer?: Promise<void> | undefined;
  final?: boolean;
  onSend?: () => void;
}): ReactNode {
  const [retrying, setRetrying] = useState(false);
  const [failed, setFailed] = useState(true);
  const [ended, setEnded] = useState(false);
  const again = () => {
    onSend?.();
    if (answer === undefined) {
      setFailed(false);
      return;
    }
    setRetrying(true);
    void answer.then(
      () => {
        setRetrying(false);
        if (final) setEnded(true);
        else setFailed(false);
      },
      () => setRetrying(false)
    );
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

test("Retry of a write says that it retries while the write is out, and says Retry again once it is refused", async () => {
  const answer = Promise.withResolvers<void>();
  let writes = 0;
  const view = render(
    <RetryPage
      answer={answer.promise}
      onSend={() => {
        writes += 1;
      }}
    />
  );
  try {
    const retry = screen.getByRole("button", { name: "Retry" });
    await pressHeld(userEvent.setup(), retry, {
      busy: { words: "Retrying…" },
      name: "Retry",
      sent: () => writes,
    });
    await act(async () => answer.reject(new Error("refused")));
    expect(retry).not.toHaveAttribute("aria-disabled");
    expectWords(retry, { words: "Retry" });
  } finally {
    disarm();
    view.unmount();
  }
});

function RetryBesideSave({ onSave }: { onSave: () => Promise<void> }): ReactNode {
  const [saving, setSaving] = useState(false);
  return (
    <main>
      <button
        onClick={() => {
          setSaving(true);
          void onSave().then(() => setSaving(false));
        }}
        type="button"
      >
        Save
      </button>
      <QueryError message="References unavailable" onRetry={() => undefined} retrying={saving} />
    </main>
  );
}

test("Retry of a write keeps its own words while a write that another button sent holds it", async () => {
  const answer = Promise.withResolvers<void>();
  const view = render(<RetryBesideSave onSave={() => answer.promise} />);
  try {
    const retry = screen.getByRole("button", { name: "Retry" });
    await userEvent.setup().click(screen.getByRole("button", { name: "Save" }));
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expectWords(retry, { words: "Retry" });
    await act(async () => answer.resolve());
    expect(retry).not.toHaveAttribute("aria-disabled");
  } finally {
    disarm();
    view.unmount();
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
  for (const given of [{ error }, { reads: [{ error, fetchStatus: "idle" }] }] as const) {
    const view = render(
      <QueryError {...given} message="References unavailable" onRetry={() => undefined}>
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
  }
});

test("Retry stays away while a refused read is sent again, and comes with an answer it can help", () => {
  const gives = [
    (error: unknown, retrying: boolean) => ({ error, retrying }),
    (error: unknown, retrying: boolean) => ({
      reads: [{ error, fetchStatus: retrying ? "fetching" : "idle" } as const],
    }),
  ];
  for (const given of gives) {
    const line = (error: unknown, retrying: boolean): ReactNode => (
      <QueryError
        {...given(error, retrying)}
        message="References unavailable"
        onRetry={() => undefined}
      />
    );
    const view = render(line(new ApiError(404, { error: "no" }), false));
    const retry = () => screen.queryByRole("button", { name: /^Retry/ });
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
  }
});

test("one line for several reads offers Retry while one of them can be read again", () => {
  const refused = new ApiError(403, { error: "no" });
  const lost = new ApiError(503, { error: "no" });
  const line = (errors: readonly unknown[]): ReactNode => (
    <QueryError
      error={errors[0]}
      message="References unavailable"
      onRetry={() => undefined}
      reads={errors.map((error) => ({ error, fetchStatus: "idle" }))}
    />
  );
  const view = render(line([refused, lost]));
  const retry = () => screen.queryByRole("button", { name: "Retry" });
  try {
    expect(retry()).not.toBeNull();
    view.rerender(line([refused, refused]));
    expect(retry()).toBeNull();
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
