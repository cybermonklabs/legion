import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { pressHeld } from "../__tests__/held-press";
import { AGENT_LIST_REFILLING, ApiError } from "../api/client";
import { readFailed } from "../api/page-error";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { DetailsErrorLine } from "../features/issue-page/details-error";
import { QueryError } from "./QueryError";

function Read({ read }: { read: () => Promise<string> }): ReactNode {
  const query = useQuery({ queryFn: read, queryKey: ["read"] });
  return query.isError ? (
    <QueryError
      message="References unavailable"
      onRetry={() => void query.refetch()}
      retrying={query.isFetching}
    />
  ) : (
    <p>{query.data}</p>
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
  const view = render(
    <QueryClientProvider client={client}>
      <Read read={read} />
    </QueryClientProvider>
  );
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

const GUIDE = <a href="/guide">Guide</a>;
const DISCARD_ROW = (
  <ul>
    <li>
      <button data-acts-at-once="" type="button">
        Discard
      </button>
    </li>
  </ul>
);

function rowsOf(name: string): ReactNode {
  return (
    <ul key={name}>
      <li>
        <a href="/row">{name}</a>
      </li>
    </ul>
  );
}

test.each<[string, string, (error: ReactNode) => ReactNode]>([
  [
    "a safe control of its part, where the new row has none",
    "Guide",
    (error) => (
      <section>
        {GUIDE}
        {error ?? DISCARD_ROW}
      </section>
    ),
  ],
  [
    "a safe control outside its part, where the part has none",
    "Guide",
    (error) => (
      <>
        {GUIDE}
        <section>{error ?? DISCARD_ROW}</section>
      </>
    ),
  ],
  [
    "the link of a new row whose handle acts at once",
    "Open",
    (error) => (
      <section>
        {GUIDE}
        {error ?? (
          <ul>
            <li>
              <button data-acts-at-once="" type="button">
                Move
              </button>
              <a href="/row">Open</a>
            </li>
          </ul>
        )}
      </section>
    ),
  ],
  [
    "its own part, while another part gets its first rows",
    "Guide",
    (error) => (
      <>
        <section>
          {GUIDE}
          {error}
        </section>
        <section>{error === null ? rowsOf("Other") : null}</section>
      </>
    ),
  ],
  [
    "the row above it, where that list is drawn again",
    "New row",
    (error) => (
      <section>
        {GUIDE}
        {rowsOf(error === null ? "New row" : "Old row")}
        {error}
      </section>
    ),
  ],
])("a read's Retry that goes as rows land gives the focus to %s", async (_to, name, draw) => {
  function Page(): ReactNode {
    const [error, setError] = useState<Error | null>(new Error("down"));
    return (
      <main>
        {draw(
          error === null ? null : (
            <QueryError
              message="Could not load the sources."
              onRetry={() => setError(null)}
              reads={[{ error, fetchStatus: "idle" }]}
            />
          )
        )}
      </main>
    );
  }
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<Page />);
  try {
    const user = userEvent.setup();
    act(() => screen.getByRole("button", { name: "Retry" }).focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(screen.getByRole("link", { name })).toHaveFocus();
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
