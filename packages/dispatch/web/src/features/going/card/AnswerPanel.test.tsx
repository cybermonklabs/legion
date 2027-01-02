import { afterEach, beforeAll, beforeEach, expect, mock, spyOn, test } from "bun:test";
import {
  GOING_ERROR_ANSWER_DID_NOT_ARRIVE,
  GOING_ERROR_ANSWER_FAILED,
  GOING_ERROR_NO_MODEL_CONFIGURED,
  GOING_ERROR_SEARCH_FAILED,
  GOING_EVENT_CHANGED,
  GOING_EVENT_END,
  GOING_EVENT_ERROR,
  GOING_EVENT_ITEM,
  GOING_EVENT_REPLACE,
  GOING_EVENT_TEXT,
  GOING_EVENT_WAIT,
} from "@legion/contracts";
import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { renderWithQueries } from "../../../__tests__/query-provider";
import { installResizeObserver, type ResizeControl } from "../../../__tests__/scroll-box";
import { api } from "../../../api/client";
import { clockWords } from "../../../lib/clock-words";
import { artifactVersionUrl } from "../../artifacts/version-address";
import { LinkClickHost } from "../../refs/link-open";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { AnswerBlock } from "../../search/blocks/AnswerBlock";
import { AnswerPanel } from "./AnswerPanel";
import { freshAnswer, type GoingAnswer, type ShortGoingEvent, withFrame } from "./useGoingAnswer";

beforeAll(warmMarkdownRenderer);

let resize: ResizeControl;
beforeEach(() => {
  resize = installResizeObserver();
});
afterEach(() => {
  resize.restore();
});

function answerOf(frames: readonly ShortGoingEvent[]): GoingAnswer {
  return frames.reduce(withFrame, freshAnswer("what is open in DEMO?", "run-1"));
}

function draw(
  answer: GoingAnswer,
  {
    children,
    onOpenInPanel,
    onStop,
  }: { children?: ReactNode; onOpenInPanel?: () => void; onStop?: () => void } = {}
): HTMLElement {
  renderWithQueries(
    <MemoryRouter>
      <AnswerPanel answer={answer} onOpenInPanel={onOpenInPanel} onStop={onStop} stale={false}>
        {children}
      </AnswerPanel>
    </MemoryRouter>
  );
  return screen.getByTestId("going-answer");
}

const text = (words: string): ShortGoingEvent => ({
  data: { text: words },
  event: GOING_EVENT_TEXT,
});
const plan: ShortGoingEvent = {
  data: { href: "/DEMO/artifact/plan-md", id: "plan-md", kind: "document", title: "Plan" },
  event: GOING_EVENT_ITEM,
};
const end = (items: number): ShortGoingEvent => ({
  data: { items, words: 4 },
  event: GOING_EVENT_END,
});
const failure = (code: string): ShortGoingEvent => ({ data: { code }, event: GOING_EVENT_ERROR });

test("a streaming answer draws its text so far and its sources, busy, with Stop and no Open in panel where none is offered", () => {
  const card = draw(answerOf([text("Two issues are open\\."), plan]), { onStop: () => undefined });
  expect(card.dataset.state).toBe("streaming");
  expect(card.getAttribute("aria-busy")).toBe("true");
  expect(screen.getByTestId("going-answer-text").textContent).toBe("Two issues are open.");
  const source = within(screen.getByTestId("going-answer-items")).getByRole("link", {
    name: "Plan",
  });
  expect(source.getAttribute("href")).toBe("/DEMO/artifact/plan-md");
  expect(screen.getByTestId("going-answer-stop").textContent).toBe("Stop");
  expect(screen.queryByTestId("going-answer-open")).toBeNull();
});

test("the answer actions are native buttons and only Stop leaves focus in the question", async () => {
  const user = userEvent.setup();
  const onStop = mock(() => {});
  const onOpenInPanel = mock(() => {});
  renderWithQueries(
    <MemoryRouter>
      <input aria-label="Question" />
      <AnswerPanel
        answer={answerOf([text("Two issues are open\\.")])}
        onOpenInPanel={onOpenInPanel}
        onStop={onStop}
        stale={false}
      />
    </MemoryRouter>
  );
  const question = screen.getByRole("textbox", { name: "Question" });
  const stop = screen.getByRole("button", { name: "Stop" });
  const open = screen.getByRole("button", { name: "Open in panel" });

  expect(stop).toBe(screen.getByTestId("going-answer-stop"));
  expect(open).toBe(screen.getByTestId("going-answer-open"));
  for (const button of [stop, open]) {
    expect(button).toBeInstanceOf(HTMLButtonElement);
    expect(button.getAttribute("type")).toBe("button");
  }

  await user.click(question);
  expect(document.activeElement).toBe(question);

  await user.pointer({ keys: "[MouseLeft>]", target: stop });
  expect(document.activeElement, "Stop's press moved focus off the question").toBe(question);
  expect(onStop).not.toHaveBeenCalled();
  await user.pointer({ keys: "[/MouseLeft]", target: stop });
  expect(document.activeElement).toBe(question);
  expect(onStop).toHaveBeenCalledTimes(1);
  expect(onOpenInPanel).not.toHaveBeenCalled();

  await user.pointer({ keys: "[MouseLeft>]", target: open });
  expect(document.activeElement, "Open in panel's press did not take focus").toBe(open);
  expect(onOpenInPanel).not.toHaveBeenCalled();
  await user.pointer({ keys: "[/MouseLeft]", target: open });
  expect(onOpenInPanel).toHaveBeenCalledTimes(1);
  expect(onStop).toHaveBeenCalledTimes(1);
});

test("an inline issue citation takes the current router to the issue", async () => {
  const key = "CORE-1";
  const href = `/issues/${key}`;
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key,
    project: "CORE",
    status: "todo",
    title: "Quasar log",
  });
  const answer = answerOf([
    text(`Read ${key}.`),
    { data: { href, id: key, kind: "issue", title: "Quasar log" }, event: GOING_EVENT_ITEM },
    end(1),
  ]);
  function Location() {
    return <output data-testid="router-path">{useLocation().pathname}</output>;
  }
  const view = renderWithQueries(
    <MemoryRouter>
      <Location />
      <AnswerPanel answer={answer} onOpenInPanel={undefined} onStop={undefined} stale={false} />
    </MemoryRouter>
  );
  try {
    const citation = await within(screen.getByTestId("going-answer-text")).findByRole("link");
    expect(citation.getAttribute("href")).toBe(href);
    await userEvent.setup().click(citation);
    expect(screen.getByTestId("router-path").textContent).toBe(href);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

test("a click on a link stored at an old download address leaves the page open and downloads the file", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      {
        id: "shot",
        kind: "image",
        latest_version: 3,
        name: "shot.png",
        primary: false,
        slug: "shot-png",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "todo",
    title: "Quasar log",
  });
  const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
  const answer = answerOf([
    text("[the file](/api/v1/issues/CORE-1/artifacts/shot-png/versions/1?download=true)"),
    end(0),
  ]);
  function Location() {
    return <output data-testid="router-path">{useLocation().pathname}</output>;
  }
  const view = renderWithQueries(
    <MemoryRouter>
      <LinkClickHost />
      <Location />
      <AnswerPanel answer={answer} onOpenInPanel={undefined} onStop={undefined} stale={false} />
    </MemoryRouter>
  );
  try {
    const link = await within(screen.getByTestId("going-answer-text")).findByRole("link");
    await userEvent.setup().click(link);
    expect(screen.getByTestId("router-path").textContent).toBe("/");
    await waitFor(() =>
      expect(assign.mock.calls).toEqual([[artifactVersionUrl("shot", 1, { download: true })]])
    );
  } finally {
    view.unmount();
    assign.mockRestore();
    summary.mockRestore();
  }
});

test("an issue link in the answer table takes the current router to the issue", async () => {
  const key = "CORE-1";
  const href = `/issues/${key}`;
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key,
    project: "CORE",
    status: "todo",
    title: "Quasar log",
  });
  const answer = answerOf([end(0)]);
  const block = {
    kind: "table",
    rows: [{ key, title: "Quasar log" }],
    spec: { columns: ["key", "title"], params: {}, source: "read_progress", table: "issues" },
    title: "Open issues",
  } as const;
  function Location() {
    return <output data-testid="router-path">{useLocation().pathname}</output>;
  }
  const view = renderWithQueries(
    <MemoryRouter>
      <Location />
      <AnswerPanel answer={answer} onOpenInPanel={undefined} onStop={undefined} stale={false}>
        <AnswerBlock block={block} />
      </AnswerPanel>
    </MemoryRouter>
  );
  try {
    const link = await within(screen.getByRole("table")).findByRole("link");
    expect(link.getAttribute("href")).toBe(href);
    await userEvent.setup().click(link);
    expect(screen.getByTestId("router-path").textContent).toBe(href);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

test("an answer the server replaced shows only the answer that took its place, and says so", () => {
  draw(
    answerOf([
      text("The first answer"),
      plan,
      { data: {}, event: GOING_EVENT_REPLACE },
      text("The second"),
    ])
  );
  expect(screen.getByTestId("going-answer-text").textContent).toBe("The second");
  expect(screen.queryByTestId("going-answer-items")).toBeNull();
  expect(screen.getByTestId("going-answer-replaced").textContent).toBe(
    "Dispatch replaced the first answer."
  );
});

test("an answer whose links the server took out shows their words, and says nothing of how the server checked it", () => {
  const card = draw(
    answerOf([
      text("DEMO\\-7 is blocked by DEMO\\-3."),
      { data: { dropped: 1 }, event: GOING_EVENT_CHANGED },
      end(0),
    ])
  );
  expect(screen.getByTestId("going-answer-text").textContent).toBe("DEMO-7 is blocked by DEMO-3.");
  expect(screen.queryByTestId("going-answer-changed")).toBeNull();
  expect(card.textContent).not.toContain("dropped");
});

test("an answer the person stopped keeps what it drew, settled, and says they stopped it", () => {
  const stopped: GoingAnswer = { ...answerOf([text("Part of"), plan]), state: "stopped" };
  const card = draw(stopped);
  expect(card.dataset.state).toBe("stopped");
  expect(card.getAttribute("aria-busy")).toBe("false");
  expect(screen.getByTestId("going-answer-text").textContent).toBe("Part of");
  expect(screen.getByTestId("going-answer-stopped").textContent).toBe("You stopped this answer.");
  expect(screen.queryByTestId("going-answer-stop")).toBeNull();
});

test("a failed answer says why in words, and names the full answer only where the card offers Open in panel", () => {
  const failed = answerOf([failure(GOING_ERROR_ANSWER_FAILED)]);
  const card = draw(failed);
  expect(card.dataset.state).toBe("failed");
  expect(screen.getByTestId("going-answer-error").textContent).toBe(
    "Dispatch could not reach the model."
  );
  expect(screen.queryByTestId("going-answer-open")).toBeNull();
});

test("an answer whose search failed names the search and not the model", () => {
  draw(answerOf([failure(GOING_ERROR_SEARCH_FAILED)]));
  expect(screen.getByTestId("going-answer-error").textContent).toBe(
    "The search for this answer failed."
  );
});

test("a failed answer offering Open in panel names the full answer as its step", () => {
  draw(answerOf([failure(GOING_ERROR_ANSWER_DID_NOT_ARRIVE)]), { onOpenInPanel: () => undefined });
  expect(screen.getByTestId("going-answer-error").textContent).toBe(
    "The model did not reply. Ask for the full answer."
  );
  expect(screen.getByTestId("going-answer-open").textContent).toBe("Open in panel");
});

test("a Dispatch with no answering model says its one sentence, never a code, and offers no step", () => {
  draw(answerOf([failure(GOING_ERROR_NO_MODEL_CONFIGURED)]), { onOpenInPanel: () => undefined });
  expect(screen.getByTestId("going-answer-error").textContent).toBe(
    "Answers are off on this Dispatch: it has no answering model."
  );
  expect(screen.queryByTestId("going-answer-open")).toBeNull();
});

test("a failure this page does not know is said in words, not as its code", () => {
  draw(answerOf([failure("A_LATER_CODE")]));
  expect(screen.getByTestId("going-answer-error").textContent).toBe(
    "Dispatch could not write a short answer."
  );
});

test("a supplied chart follows the answer text and keeps its caption and source", () => {
  draw(answerOf([text("Events rose"), end(0)]), {
    children: (
      <AnswerBlock
        block={{
          kind: "chart",
          rows: [
            { events: 3, week: "2026-W44" },
            { events: 5, week: "2026-W45" },
          ],
          spec: {
            mark: "line",
            params: { project: "DEMO" },
            source: "read_project_activity",
            table: "weeks",
            x: "week",
            y: "events",
          },
          title: "Events by week",
        }}
      />
    ),
  });
  const figure = screen.getByTestId("going-block");
  expect(
    screen.getByTestId("going-answer-text").compareDocumentPosition(figure) &
      Node.DOCUMENT_POSITION_FOLLOWING
  ).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  expect(figure.dataset.kind).toBe("chart");
  expect(within(figure).getByTestId("going-block-caption").textContent).toBe("Events by week");
  expect(screen.queryByTestId("going-answer-no-source")).toBeNull();
});

test("a supplied table shows a row for each result, with its issues as chips", async () => {
  const summaries = spyOn(api, "getIssueSummary").mockImplementation(async (key: string) => ({
    documents: [],
    key,
    project: "DEMO",
    status: "todo",
    title: `The issue ${key}`,
  }));
  draw(answerOf([]), {
    children: (
      <AnswerBlock
        block={{
          kind: "table",
          rows: [
            { key: "DEMO-12", status: "todo", title: "Twelve" },
            { key: "DEMO-13", status: "done", title: "Thirteen" },
          ],
          spec: {
            columns: ["key", "status"],
            params: { project: "DEMO" },
            source: "read_progress",
            table: "issues",
          },
          title: "Open issues",
        }}
      />
    ),
  });
  const figure = screen.getByTestId("going-block");
  expect(figure.dataset.kind).toBe("table");
  expect(within(figure).getAllByRole("row")).toHaveLength(3);
  await waitFor(() => expect(screen.getAllByText(/^The issue DEMO-\d+$/u)).toHaveLength(2));
  summaries.mockRestore();
});

test("an answer that ended citing nothing and drawing no block says it names no source", () => {
  draw(answerOf([text("Nothing cites this"), end(0)]));
  expect(screen.getByTestId("going-answer-no-source").textContent).toBe(
    "This answer names no source."
  );
});

test("an answer that says it answers from general knowledge keeps that one line and adds no no-source note", () => {
  for (const [sent, said] of [
    [
      "Dispatch holds nothing about this\\. Press Enter for an answer from general knowledge\\.",
      "Dispatch holds nothing about this. Press Enter for an answer from general knowledge.",
    ],
    [
      "Two are open\\: DEMO\\-12 and DEMO\\-13\\. Press Enter for the rest, from general knowledge\\.",
      "Two are open: DEMO-12 and DEMO-13. Press Enter for the rest, from general knowledge.",
    ],
  ]) {
    draw(answerOf([text(sent), end(0)]));
    expect(screen.getByTestId("going-answer-text").textContent).toBe(said);
    expect(screen.queryByTestId("going-answer-no-source")).toBeNull();
    cleanup();
  }
});

test("an ended short answer says in its foot how many items it was given, whatever it linked, and how long it took", () => {
  const given = (count: number | undefined, items: number): ShortGoingEvent => ({
    data: count === undefined ? { items, words: 4 } : { given: count, items, words: 4 },
    event: GOING_EVENT_END,
  });
  const foot = () => screen.queryByTestId("going-answer-foot")?.textContent;
  draw(
    { ...answerOf([text("Two are open."), given(12, 2)]), tookMs: 4_200 },
    { onOpenInPanel: () => undefined }
  );
  expect(foot()).toBe("Short answer · read 12 items · in 4 s");
  cleanup();
  draw(answerOf([text("One is open."), given(1, 0)]));
  expect(foot()).toBe("Short answer · read 1 item");
  cleanup();
  draw({ ...answerOf([text("None is open."), given(0, 0)]), tookMs: 2_000 });
  expect(foot()).toBe("Short answer · in 2 s");
  cleanup();
  draw(answerOf([text("Three are open."), given(undefined, 3)]));
  expect(foot()).toBe("Short answer");
  cleanup();
  draw(answerOf([text("Two are open.")]), { onStop: () => undefined });
  expect(foot()).toBeUndefined();
});

test("an answer waiting on the model service says until when, and its next text ends the wait", () => {
  const until = new Date(Date.now() + 60 * 60 * 1000).toISOString();
  const waiting = answerOf([{ data: { until }, event: GOING_EVENT_WAIT }]);
  const { unmount } = renderWithQueries(
    <MemoryRouter>
      <AnswerPanel answer={waiting} onOpenInPanel={undefined} onStop={undefined} stale={false} />
    </MemoryRouter>
  );
  expect(screen.getByTestId("going-answer-wait").textContent).toBe(
    `Waiting for the model service until ${clockWords(Date.parse(until))}`
  );
  unmount();
  draw(withFrame(waiting, text("Here")));
  expect(screen.queryByTestId("going-answer-wait")).toBeNull();
});

test("a table between two paragraphs of the answer draws as a table in the bar's card", () => {
  draw(
    answerOf([
      text(
        "Three are open in Core, and two of them wait for a reviewer.\n\n" +
          "| Issue | State | Priority |\n| --- | --- | --- |\n| CORE-1 | In review | P1 |\n\n" +
          "CORE-1 is the oldest of the three."
      ),
      end(0),
    ])
  );
  expect(screen.getAllByRole("table").length).toBe(1);
  expect(screen.getAllByRole("row").length).toBe(2);
  expect(screen.getAllByRole("paragraph").length).toBeGreaterThanOrEqual(2);
});
