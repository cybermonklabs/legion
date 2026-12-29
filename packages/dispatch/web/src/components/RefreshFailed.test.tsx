import { expect, jest, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { realClock, tick } from "../__tests__/fake-clock";
import { afterFrameAndTasks } from "../__tests__/frames";
import { pressHeld } from "../__tests__/held-press";
import { noAnswer, refusal } from "../__tests__/kept-page";
import { usePageReads } from "../api/page-error";
import { GITHUB } from "../api/queries";
import { DispatchQueryClient } from "../api/query-client";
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

const PARTS = ["quick", "slow", "still down", "refused", "never loaded", "of GitHub"] as const;

type Part = (typeof PARTS)[number];

interface Outage {
  readonly client: DispatchQueryClient;
  readonly open: (id: string) => void;
}

const ENDS: Record<string, { asked: Record<Part, number>; end: (page: Outage) => Promise<void> }> =
  {
    "the page's own read answers again": {
      asked: { quick: 1, slow: 1, "still down": 1, refused: 0, "never loaded": 1, "of GitHub": 0 },
      end: ({ client }) => client.invalidateQueries({ queryKey: ["page", "one"] }),
    },
    "a second line goes in the same draw": {
      asked: { quick: 1, slow: 1, "still down": 2, refused: 0, "never loaded": 1, "of GitHub": 0 },
      end: ({ client }) => client.invalidateQueries({ queryKey: ["page"] }),
    },
    "an event reads all again, some parts slower than the page": {
      asked: { quick: 1, slow: 1, "still down": 2, refused: 1, "never loaded": 1, "of GitHub": 1 },
      end: ({ client }) => client.invalidateQueries(),
    },
    "the reader opens another page while the line stands": {
      asked: { quick: 0, slow: 0, "still down": 0, refused: 0, "never loaded": 0, "of GitHub": 0 },
      end: async ({ open }) => open("two"),
    },
  };

test.each(Object.keys(ENDS))(
  "after an outage, each part that had no answer is asked again, and once more only where it has none again: %s",
  async (how) => {
    const row = ENDS[how];
    if (row === undefined) throw new Error(`no row "${how}"`);
    jest.useFakeTimers();
    let down = false;
    const asked = Object.fromEntries(PARTS.map((name) => [name, 0]));
    const answer = async (failure: (() => Error) | undefined, ms = 20) => {
      await new Promise((ended) => setTimeout(ended, ms));
      if (failure !== undefined) throw failure();
      return "Loaded";
    };
    const failureOf: Record<Part, () => (() => Error) | undefined> = {
      quick: () => (down ? noAnswer : undefined),
      slow: () => (down ? noAnswer : undefined),
      "still down": () => (outage ? noAnswer : undefined),
      refused: () => (outage ? refusal : undefined),
      "never loaded": () => (down || !outage ? noAnswer : undefined),
      "of GitHub": () => (down ? noAnswer : undefined),
    };
    let outage = false;
    function Beside({ name }: { readonly name: Part }): ReactNode {
      useQuery({
        ...(name === "of GitHub" ? { ...GITHUB, refetchInterval: false as const } : {}),
        queryFn: () => {
          asked[name] = (asked[name] ?? 0) + 1;
          return answer(failureOf[name](), name === "slow" ? 200 : 20);
        },
        queryKey: ["part", name],
        staleTime: Number.POSITIVE_INFINITY,
      });
      return null;
    }
    function Line({ id }: { readonly id: string }): ReactNode {
      const queryKey = ["page", id];
      const queryFn = () => answer(down && id !== "two" ? noAnswer : undefined);
      const query = useQuery({ queryFn, queryKey, staleTime: Number.POSITIVE_INFINITY });
      return <RefreshFailed reads={usePageReads([queryKey], [query])} what="this page" />;
    }
    let open: (id: string) => void = () => undefined;
    function Pages(): ReactNode {
      const [id, setId] = useState("one");
      open = (next) => act(() => setId(next));
      return (
        <main>
          <Line id={id} />
          {how.startsWith("a second line") ? <Line id="beside" /> : null}
          {PARTS.map((name) => (
            <Beside key={name} name={name} />
          ))}
        </main>
      );
    }
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        <Pages />
      </QueryClientProvider>
    );
    try {
      await tick(400, 50);
      down = outage = true;
      await act(async () => void client.invalidateQueries());
      await tick(400, 50);
      expect(screen.getAllByText(LINE).length).toBeGreaterThan(0);
      const before = { ...asked };
      down = false;
      await act(async () => void row.end({ client, open }));
      await tick(5_000, 100);
      expect(
        Object.fromEntries(PARTS.map((name) => [name, (asked[name] ?? 0) - (before[name] ?? 0)]))
      ).toEqual(row.asked);
    } finally {
      view.unmount();
      client.clear();
      realClock();
    }
  }
);
