import { expect, jest, spyOn, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useRef, useState } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { issueListAnswer } from "../../__tests__/issue-list-answers";
import { issueSummary } from "../../__tests__/issue-picks";
import { panelOf, pickNamed } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { userOnFakeClock } from "../../__tests__/user";
import { api } from "../../api/client";
import { routeUrl } from "../../api/paths";
import { APP_QUERY_DEFAULTS } from "../../api/query-client";
import { SEARCH_DEBOUNCE_MS } from "../refs/useRefPicker";
import { AgentIssuePicker } from "./AgentMessageComposer";

type Asked = Readonly<Record<string, string>>;

const FIRST_PAGE: Asked = { limit: "50", open: "true", sort: "status" };
const LOADING = "Loading issues…";
const NO_MATCH = "No issue matches that.";
const FAILED = "Could not load issues.";

const issueOf = (number: number, change: Partial<IssueSummary> = {}): IssueSummary => ({
  ...issueSummary,
  key: `CORE-${number}`,
  rank: String(number).padStart(6, "0"),
  title: `Work ${number}`,
  ...change,
});

const ROLLOUT = "CORE-110 · Rollout plan";
const many = Array.from({ length: 120 }, (_, at) =>
  issueOf(at + 1, at + 1 === 110 ? { title: "Rollout plan" } : {})
);
const names = (issues: readonly IssueSummary[]) =>
  issues.map(({ key, title }) => `${key} · ${title}`);
const withChange = (key: string, change: Partial<IssueSummary>) =>
  many.map((issue) => (issue.key === key ? { ...issue, ...change } : issue));

function serve(rows: readonly IssueSummary[]) {
  const asked: Asked[] = [];
  const answered: Asked[] = [];
  const service = {
    answered,
    asked,
    refuses: (_query: Asked): boolean => false,
    hold: (_query: Asked): Promise<void> | undefined => undefined,
    rows,
  };
  answerRequests(
    http.get("/api/v2/issues", async ({ request }) => {
      const query: Asked = Object.fromEntries(new URL(request.url).searchParams);
      asked.push(query);
      await service.hold(query);
      answered.push(query);
      return service.refuses(query)
        ? Response.json({ error: "refused" }, { status: 400 })
        : Response.json(issueListAnswer(service.rows, request.url));
    })
  );
  return service;
}

function Host({ initial, sendingNow }: { initial: string; sendingNow: () => boolean }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const [issueKey, setIssueKey] = useState(initial);
  return (
    <div ref={box}>
      <AgentIssuePicker
        box={box}
        issueKey={issueKey}
        onPick={setIssueKey}
        sending={false}
        sendingNow={sendingNow}
      />
      <textarea aria-label="Message" />
    </div>
  );
}

const pickerClient = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });

function renderPicker({
  client = pickerClient(),
  initial = "",
  sendingNow = () => false,
}: {
  client?: QueryClient;
  initial?: string;
  sendingNow?: () => boolean;
} = {}): RenderResult {
  return render(
    <QueryClientProvider client={client}>
      <Host initial={initial} sendingNow={sendingNow} />
    </QueryClientProvider>
  );
}

const triggerOf = () => screen.getByRole("button", { name: pickNamed("Choose issue") });

async function openPicker(user: UserEvent) {
  const trigger = triggerOf();
  await user.click(trigger);
  return {
    panel: panelOf(trigger),
    search: screen.getByRole("combobox", { name: "Issue" }),
    trigger,
  };
}

const optionRows = () => [...document.querySelectorAll<HTMLElement>('[role="option"]')];
const shown = () => optionRows().map((option) => option.textContent);

function optionNamed(name: string): HTMLElement {
  const option = optionRows().find(({ textContent }) => textContent === name);
  if (option === undefined) throw new Error(`the list offers no "${name}"`);
  return option;
}

const firstPageShown = () =>
  waitFor(() => expect(shown()).toEqual(["No issue", ...names(many.slice(0, 50))]));

async function search(user: UserEvent, box: HTMLElement, text: string): Promise<void> {
  await user.clear(box);
  await user.paste(text);
}

function scrollTo(panel: HTMLElement, below: number): void {
  Object.defineProperties(panel, {
    clientHeight: { configurable: true, value: 286 },
    scrollHeight: { configurable: true, value: 1_286 },
    scrollTop: { configurable: true, value: 1_000 - below, writable: true },
  });
  act(() => void panel.dispatchEvent(new Event("scroll")));
}

test.each([
  ["part of its key", "re-110"],
  ["part of its title, in other letters", "LLOUT"],
])("an issue that is not on the first page is found by %s", async (_what, text) => {
  const service = serve(many);
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { search: box, trigger } = await openPicker(user);
    await firstPageShown();
    await search(user, box, text);
    await waitFor(() => expect(shown()).toEqual([ROLLOUT]));
    expect(service.asked).toEqual([FIRST_PAGE, { ...FIRST_PAGE, q: text }]);
    await user.keyboard("{Enter}");
    expect(trigger).toHaveTextContent("Issue: CORE-110");
    expect(screen.getByRole("textbox", { name: "Message" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("scrolling to the end reads the next page, until every open issue is offered in the list's order", async () => {
  const service = serve([...many, issueOf(121, { status: "done" })]);
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { panel, trigger } = await openPicker(user);
    await firstPageShown();
    scrollTo(panel, 400);
    await afterFrameAndTasks();
    expect(service.asked, "the middle of the list reads nothing").toEqual([FIRST_PAGE]);

    scrollTo(panel, 4);
    await waitFor(() => expect(shown()).toHaveLength(101));
    expect(shown()).not.toContain(ROLLOUT);
    scrollTo(panel, 4);
    await waitFor(() => expect(shown()).toEqual(["No issue", ...names(many)]));
    expect(service.asked).toHaveLength(3);

    scrollTo(panel, 4);
    await afterFrameAndTasks();
    expect(service.asked, "the last page has none after it").toHaveLength(3);
    await user.click(optionNamed(ROLLOUT));
    expect(trigger).toHaveTextContent("Issue: CORE-110");
  } finally {
    view.unmount();
  }
});

test("an issue that moves below the first page before the second is read is offered once", async () => {
  const service = serve(many);
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { panel } = await openPicker(user);
    await firstPageShown();
    service.rows = withChange("CORE-10", { rank: "000060a" });
    scrollTo(panel, 4);
    await waitFor(() => expect(shown()).toContain("CORE-99 · Work 99"));
    expect(shown().filter((name) => name === "CORE-10 · Work 10")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("the rows held after a scroll are read again in one request", async () => {
  const service = serve(many);
  const user = userEvent.setup();
  const client = pickerClient();
  const view = renderPicker({ client });
  try {
    const { panel } = await openPicker(user);
    await firstPageShown();
    scrollTo(panel, 4);
    await waitFor(() => expect(shown()).toHaveLength(101));
    service.rows = withChange("CORE-99", { title: "Renamed" });
    service.asked.length = 0;
    await act(async () => client.invalidateQueries({ queryKey: ["agents", "issue-picker"] }));
    await waitFor(() => expect(shown()).toContain("CORE-99 · Renamed"));
    expect(shown()).toHaveLength(101);
    expect(service.asked).toEqual([{ ...FIRST_PAGE, limit: "100" }]);

    scrollTo(panel, 4);
    await waitFor(() => expect(shown()).toHaveLength(121));
  } finally {
    view.unmount();
  }
});

test.each(["came before", "comes after"])(
  "picking an issue from an older list that %s the answer that it closed keeps it closed",
  async (order) => {
    const service = serve(many);
    const user = userEvent.setup();
    const client = pickerClient();
    const view = renderPicker({ client, initial: "CORE-3" });
    const older = Promise.withResolvers<void>();
    try {
      const { trigger } = await openPicker(user);
      await firstPageShown();
      service.rows = withChange("CORE-3", { last_seq: 9, status: "done" });
      service.hold = ({ key }) => (key === undefined ? older.promise : undefined);
      act(() => void client.invalidateQueries({ queryKey: ["agents", "issue-picker"] }));
      await waitFor(() => expect(shown()).toContain("CORE-3 (closed)"));
      if (order === "comes after") {
        service.rows = many;
        older.resolve();
        await waitFor(() => expect(client.isFetching()).toBe(0));
      }
      await user.click(optionNamed("CORE-3 (closed)"));
      expect(trigger).toHaveTextContent("Issue: CORE-3 (closed)");
    } finally {
      older.resolve();
      view.unmount();
    }
  }
);

test("an issue picked from an older list after its own read found nothing is read again at the next opening", async () => {
  const service = serve(many);
  const user = userEvent.setup();
  const client = pickerClient();
  client.setDefaultOptions({ queries: APP_QUERY_DEFAULTS });
  const view = renderPicker({ client, initial: "CORE-3" });
  try {
    const { trigger } = await openPicker(user);
    await firstPageShown();
    service.rows = many.filter(({ key }) => key !== "CORE-3");
    service.hold = ({ key }) => (key === undefined ? new Promise<void>(() => {}) : undefined);
    act(() => void client.invalidateQueries({ queryKey: ["agents", "issue-picker"] }));
    await waitFor(() => expect(shown()).toContain("CORE-3 (closed)"));
    await user.click(optionNamed("CORE-3 (closed)"));
    const asked = service.asked.length;
    await openPicker(user);
    expect(service.asked.slice(asked)).toContainEqual({
      key: "CORE-3",
      limit: "1",
      sort: "status",
    });
    await waitFor(() => expect(trigger).toHaveTextContent("Issue: CORE-3 (closed)"));
  } finally {
    view.unmount();
  }
});

test("a chosen issue that cannot be read says so beside the title that it had", async () => {
  const service = serve(many);
  const user = userEvent.setup();
  const client = pickerClient();
  const view = renderPicker({ client, initial: "CORE-110" });
  try {
    const { panel } = await openPicker(user);
    await waitFor(() => expect(shown()).toContain(ROLLOUT));
    expect(panel).not.toHaveTextContent("Could not read CORE-110.");
    service.refuses = ({ key }) => key !== undefined;
    await act(async () => client.invalidateQueries({ queryKey: ["agents", "issue-picker"] }));
    await waitFor(() => expect(panel).toHaveTextContent("Could not read CORE-110."));
    expect(shown()).toContain(ROLLOUT);
    service.refuses = () => false;
    await act(async () => client.invalidateQueries({ queryKey: ["agents", "issue-picker"] }));
    await waitFor(() => expect(panel).not.toHaveTextContent("Could not read CORE-110."));
  } finally {
    view.unmount();
  }
});

test("the text is asked for once the typing pauses, not at each letter", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const listIssuePage = spyOn(api, "listIssuePage").mockImplementation(async (query) =>
    issueListAnswer(many, routeUrl("/api/v2/issues", {}, query))
  );
  const view = renderPicker();
  const texts = () => listIssuePage.mock.calls.map(([query]) => query.q);
  try {
    const { search: box } = await openPicker(user);
    await tick(0);
    await user.type(box, "roll");
    await tick(SEARCH_DEBOUNCE_MS - 20);
    expect(texts()).toEqual([undefined]);
    await tick(20);
    expect(texts()).toEqual([undefined, "roll"]);
  } finally {
    realClock();
    view.unmount();
    listIssuePage.mockRestore();
  }
});

test("the rows that match stay while a new text is read, and a late answer to an older text replaces nothing", async () => {
  const service = serve(withChange("CORE-2", { title: "Roadmap" }));
  const older = Promise.withResolvers<void>();
  const newer = Promise.withResolvers<void>();
  service.hold = ({ q }) =>
    q === "road" ? older.promise : q === "roll" ? newer.promise : undefined;
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { panel, search: box } = await openPicker(user);
    await waitFor(() => expect(shown()).toHaveLength(51));
    await search(user, box, "road");
    expect(shown()).toEqual(["CORE-2 · Roadmap"]);
    await waitFor(() => expect(service.asked.at(-1)?.q).toBe("road"));
    expect(shown()).toEqual(["CORE-2 · Roadmap"]);
    expect(panel).toHaveTextContent(LOADING);

    await search(user, box, "roll");
    await waitFor(() => expect(service.asked.at(-1)?.q).toBe("roll"));
    expect(shown()).toEqual([]);
    expect(panel).toHaveTextContent(LOADING);
    expect(panel).not.toHaveTextContent(NO_MATCH);
    newer.resolve();
    await waitFor(() => expect(shown()).toEqual([ROLLOUT]));
    expect(panel).not.toHaveTextContent(LOADING);

    older.resolve();
    await waitFor(() => expect(service.answered.map(({ q }) => q)).toContain("road"));
    await afterFrameAndTasks();
    expect(shown()).toEqual([ROLLOUT]);
  } finally {
    older.resolve();
    newer.resolve();
    view.unmount();
  }
});

test.each([
  ["the whole label", ROLLOUT, "Rollout plan"],
  ["the end of the key and the start of the title", "re-110 · r", "re-110"],
])("%s finds the issue, as the label holds it", async (_what, text, q) => {
  const service = serve(many);
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { search: box } = await openPicker(user);
    await firstPageShown();
    await search(user, box, text);
    await waitFor(() => expect(shown()).toEqual([ROLLOUT]));
    expect(service.asked.at(-1)).toEqual({ ...FIRST_PAGE, q });
  } finally {
    view.unmount();
  }
});

test("a text that leaves too few rows to scroll reads on by itself until all its issues are offered", async () => {
  serve(many);
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { panel, search: box } = await openPicker(user);
    await firstPageShown();
    await search(user, box, "1 · work");
    const matching = names(many).filter((name) => name.toLowerCase().includes("1 · work"));
    expect(matching).toHaveLength(12);
    await waitFor(() => expect(shown()).toEqual(matching));
    await waitFor(() => expect(panel).not.toHaveTextContent(LOADING));
  } finally {
    view.unmount();
  }
});

test("a text longer than the server takes is cut for the server, and the rest of it still narrows the list", async () => {
  const start = `${"x".repeat(199)}🚀`;
  const service = serve([
    ...many,
    issueOf(121, { title: `${start} first` }),
    issueOf(122, { title: `${start} second` }),
  ]);
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { search: box } = await openPicker(user);
    await firstPageShown();
    await search(user, box, `  ${start} second`);
    await waitFor(() => expect(shown()).toEqual([`CORE-122 · ${start} second`]));
    expect(service.asked.at(-1)).toEqual({ ...FIRST_PAGE, q: start });
  } finally {
    view.unmount();
  }
});

test("a browser in Turkish hides no issue that the server found", async () => {
  serve([issueOf(1, { key: "INFRA-7", title: "FIX IT" })]);
  const lower = String.prototype.toLocaleLowerCase;
  const turkish = spyOn(String.prototype, "toLocaleLowerCase").mockImplementation(function (
    this: string
  ) {
    return lower.call(this, "tr");
  });
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { panel, search: box } = await openPicker(user);
    await waitFor(() => expect(shown()).toContain("INFRA-7 · FIX IT"));
    await search(user, box, "infra-7");
    await waitFor(() => expect(panel).not.toHaveTextContent(LOADING));
    expect(shown()).toEqual(["INFRA-7 · FIX IT"]);
  } finally {
    view.unmount();
    turkish.mockRestore();
  }
});

test("an open chosen issue that no page read so far holds is not called closed, and never stands twice", async () => {
  const service = serve(many);
  const chosen = Promise.withResolvers<void>();
  service.hold = ({ key }) => (key === undefined ? undefined : chosen.promise);
  const user = userEvent.setup();
  const view = renderPicker({ initial: "CORE-110" });
  const pinned = (name: string) => ["No issue", name, ...names(many.slice(0, 50))];
  try {
    expect(service.asked).toEqual([]);
    const { panel, trigger } = await openPicker(user);
    await waitFor(() => expect(shown()).toEqual(pinned("CORE-110")));
    expect(trigger).toHaveTextContent("Issue: CORE-110");
    expect(trigger).not.toHaveTextContent("(closed)");
    expect(service.asked).toHaveLength(2);
    expect(service.asked).toContainEqual(FIRST_PAGE);
    expect(service.asked).toContainEqual({ key: "CORE-110", limit: "1", sort: "status" });

    chosen.resolve();
    await waitFor(() => expect(shown()).toEqual(pinned(ROLLOUT)));
    expect(optionNamed(ROLLOUT)).toHaveAttribute("aria-selected", "true");
    expect(trigger).not.toHaveTextContent("(closed)");

    scrollTo(panel, 4);
    await waitFor(() => expect(shown()).toHaveLength(102));
    scrollTo(panel, 4);
    await waitFor(() => expect(shown()).toEqual(["No issue", ...names(many)]));
  } finally {
    chosen.resolve();
    view.unmount();
  }
});

test("a closed chosen issue is called closed by its own answer, before the list has one, and stays an option", async () => {
  const service = serve(withChange("CORE-7", { status: "done" }));
  const list = Promise.withResolvers<void>();
  service.hold = ({ key }) => (key === undefined ? list.promise : undefined);
  const user = userEvent.setup();
  const view = renderPicker({ initial: "CORE-7" });
  try {
    expect(triggerOf()).not.toHaveTextContent("(closed)");
    const { search: box, trigger } = await openPicker(user);
    await waitFor(() => expect(trigger).toHaveTextContent("Issue: CORE-7 (closed)"));
    expect(shown()).toEqual([]);

    list.resolve();
    await waitFor(() => expect(shown()).toHaveLength(52));
    expect(shown().slice(0, 3)).toEqual(["No issue", "CORE-7 (closed)", "CORE-1 · Work 1"]);
    expect(optionNamed("CORE-7 (closed)")).toHaveAttribute("aria-selected", "true");
    await search(user, box, "core-7 (");
    expect(shown()).toEqual(["CORE-7 (closed)"]);
  } finally {
    list.resolve();
    view.unmount();
  }
});

test.each([
  ["opened again", withChange("CORE-3", { status: "done" })],
  ["can be read again", many.filter(({ key }) => key !== "CORE-3")],
])("an issue that %s is not called closed once it is picked from the list", async (_, before) => {
  const service = serve(before);
  const user = userEvent.setup();
  const view = renderPicker({ initial: "CORE-3" });
  try {
    const { trigger } = await openPicker(user);
    await waitFor(() => expect(shown()).toContain("CORE-3 (closed)"));
    await user.click(optionNamed("No issue"));
    expect(trigger).toHaveTextContent("Issue: No issue");

    service.rows = many;
    await openPicker(user);
    await waitFor(() => expect(shown()).toContain("CORE-3 · Work 3"));
    await user.click(optionNamed("CORE-3 · Work 3"));
    expect(trigger).toHaveTextContent("Issue: CORE-3");
    expect(trigger).not.toHaveTextContent("(closed)");
  } finally {
    view.unmount();
  }
});

test("the list says that it loads, that nothing matches and that it could not be read", async () => {
  const service = serve(many);
  const first = Promise.withResolvers<void>();
  service.hold = () => first.promise;
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { panel, search: box } = await openPicker(user);
    expect(shown()).toEqual([]);
    expect(panel).toHaveTextContent(LOADING);
    first.resolve();
    await firstPageShown();
    expect(panel).not.toHaveTextContent(LOADING);

    await search(user, box, "nothing has this");
    await waitFor(() => expect(panel).toHaveTextContent(NO_MATCH));
    expect(service.answered.at(-1)).toEqual({ ...FIRST_PAGE, q: "nothing has this" });
    expect(shown()).toEqual([]);

    service.refuses = () => true;
    await user.paste(" nor this");
    await waitFor(() => expect(panel).toHaveTextContent(FAILED));
    expect(panel).not.toHaveTextContent(NO_MATCH);
  } finally {
    first.resolve();
    view.unmount();
  }
});

test("a next page that cannot be read leaves the rows and says so, and a scroll to the end asks again", async () => {
  const service = serve(many);
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { panel } = await openPicker(user);
    await firstPageShown();
    service.refuses = () => true;
    scrollTo(panel, 4);
    await waitFor(() => expect(panel).toHaveTextContent(FAILED));
    expect(shown()).toHaveLength(51);
    expect(service.asked).toHaveLength(2);

    service.refuses = () => false;
    scrollTo(panel, 4);
    await waitFor(() => expect(shown()).toHaveLength(101));
    expect(panel).not.toHaveTextContent(FAILED);
  } finally {
    view.unmount();
  }
});

test("a picker that opens again lists every issue, whatever was typed before", async () => {
  const service = serve(many);
  const user = userEvent.setup();
  const view = renderPicker();
  try {
    const { search: box } = await openPicker(user);
    await firstPageShown();
    await search(user, box, "rollout");
    await waitFor(() => expect(shown()).toEqual([ROLLOUT]));
    await user.keyboard("{Escape}");
    expect(triggerOf()).toHaveAttribute("aria-expanded", "false");
    await openPicker(user);
    await firstPageShown();
    expect(service.asked.filter(({ q }) => q !== undefined)).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("a letter typed on the button while a send goes out opens nothing, and the next opening lists every issue", async () => {
  const service = serve(many);
  let sends = true;
  const user = userEvent.setup();
  const view = renderPicker({ sendingNow: () => sends });
  try {
    act(() => triggerOf().focus());
    await user.keyboard("r");
    expect(triggerOf()).toHaveAttribute("aria-expanded", "false");
    expect(service.asked).toEqual([]);

    sends = false;
    const { panel } = await openPicker(user);
    await firstPageShown();
    expect(panel, "no other text is waited for").not.toHaveTextContent(LOADING);
    expect(service.asked).toEqual([FIRST_PAGE]);
  } finally {
    view.unmount();
  }
});
