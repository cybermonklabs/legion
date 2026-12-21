import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { pressHeld } from "../__tests__/held-press";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { QueryError } from "./QueryError";

/** A read drawn as the Artifacts tab draws its references: its answer, or, once a read of it
 *  failed, the line that says so, with Retry held while a read is out. */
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

// A read that answered and then failed draws the line over the answer it still holds, so the line
// stands while the read Retry sends is out. Retry is held then, never disabled: the browser takes
// the focus off a control that turns disabled, which would leave the keyboard reader who pressed it
// on the page's body. Held, it keeps the focus, and a second press sends no second read.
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

/** A retry that clears its error at the press, before the request has a new answer. */
function ClearsOnRetry(): ReactNode {
  const [failed, setFailed] = useState(true);
  return (
    <main>
      <button type="button">Back</button>
      {failed ? (
        <QueryError message="References unavailable" onRetry={() => setFailed(false)} />
      ) : null}
    </main>
  );
}

test("Retry hands the focus on when its press takes the error away", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<ClearsOnRetry />);
  try {
    const back = screen.getByRole("button", { name: "Back" });
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(back);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

/** Retry sends a read whose answer takes the error line away. The disabled case keeps the line and
 *  sets native `disabled` on Retry when the answer draws, since `retrying` never sets it. */
function RetryLanding({
  answer,
  loss,
}: {
  answer: Promise<void>;
  loss: "removed at landing" | "disabled at landing";
}): ReactNode {
  const [retrying, setRetrying] = useState(false);
  const [done, setDone] = useState(false);
  const line = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (done && loss === "disabled at landing") {
      const button = line.current?.querySelector("button");
      if (button !== undefined && button !== null) button.disabled = true;
    }
  }, [done, loss]);
  return (
    <main>
      <button type="button">Back</button>
      <div ref={line}>
        {!done || loss === "disabled at landing" ? (
          <QueryError
            message="References unavailable"
            onRetry={() => {
              setRetrying(true);
              void answer.then(() => {
                setRetrying(false);
                setDone(true);
              });
            }}
            retrying={retrying}
          />
        ) : null}
      </div>
    </main>
  );
}

test.each([
  ["Retry hands the focus on when the landing takes the error away", "removed at landing"],
  ["Retry hands the focus on when the landing disables it", "disabled at landing"],
] as const)("%s", async (_name, loss) => {
  const answer = Promise.withResolvers<void>();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<RetryLanding answer={answer.promise} loss={loss} />);
  try {
    const back = screen.getByRole("button", { name: "Back" });
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(document.activeElement).toBe(retry);
    await act(async () => answer.resolve());
    await afterFrameAndTasks();
    if (loss === "disabled at landing") expect(retry).toBeDisabled();
    else expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(back);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});
