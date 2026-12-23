import { afterEach, beforeAll, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import type { MermaidDrawing } from "@legion/proof-editor/mermaid";
import * as mermaidRenderer from "@legion/proof-editor/mermaid-render";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { quietConsoleError } from "../../__tests__/act-warnings";
import { realClock, tick } from "../../__tests__/fake-clock";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { userOnFakeClock } from "../../__tests__/user";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import * as codeHighlighting from "./code-highlighting";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  MERMAID_PENDING_ATTRIBUTE,
  mermaidDrawsSettled,
  requestMermaidDrawing,
  resetMermaidDiagrams,
} from "./mermaid-diagrams";
import {
  answerMermaidRequest,
  type MermaidReply,
  type MermaidRequest,
} from "./mermaid-render.worker";
import { type PageTasks, pageTasks } from "./painted-holders-fixture";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function withQueries(children: ReactNode): ReactNode {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

class FakeWorker {
  static created: FakeWorker[] = [];
  static answer: (request: MermaidRequest) => MermaidReply | undefined = answerMermaidRequest;
  static startFails = false;
  static readyDelayMs = 0;
  static sent: string[] = [];

  terminated = false;
  private readonly listeners: Record<string, ((event: unknown) => void)[]> = {
    error: [],
    message: [],
  };

  constructor() {
    FakeWorker.created.push(this);
    const fails = FakeWorker.startFails;
    setTimeout(() => {
      if (fails) this.emit("error", new Event("error"));
      else this.emit("message", { data: { ready: true } });
    }, FakeWorker.readyDelayMs);
  }

  addEventListener(type: string, listener: (event: unknown) => void): void {
    this.listeners[type]?.push(listener);
  }

  postMessage(request: MermaidRequest): void {
    FakeWorker.sent.push(request.source);
    setTimeout(() => {
      const reply = FakeWorker.answer(request);
      if (reply !== undefined) this.emit("message", { data: reply });
    }, 0);
  }

  terminate(): void {
    this.terminated = true;
  }

  fail(): void {
    this.emit("error", new Event("error"));
  }

  private emit(type: string, event: unknown): void {
    if (this.terminated) return;
    for (const listener of this.listeners[type] ?? []) listener(event);
  }
}

describe("Mermaid diagrams", () => {
  const pageWorker = globalThis.Worker;

  beforeEach(() => {
    FakeWorker.created = [];
    FakeWorker.answer = answerMermaidRequest;
    FakeWorker.startFails = false;
    FakeWorker.readyDelayMs = 0;
    FakeWorker.sent = [];
    globalThis.Worker = FakeWorker as unknown as typeof Worker;
    resetMermaidDiagrams();
  });

  afterEach(() => {
    resetMermaidDiagrams();
    globalThis.Worker = pageWorker;
  });

  const fence = (source: string): string => `\`\`\`mermaid\n${source}\n\`\`\`\n`;
  const figuresIn = (container: HTMLElement): HTMLElement[] =>
    Array.from(container.querySelectorAll<HTMLElement>("figure.dispatch-mermaid"));
  const diagramIn = (figure: Element): Element | null | undefined =>
    figure
      .querySelector(".dispatch-mermaid-preview")
      ?.shadowRoot?.querySelector('svg[role="img"][aria-label="Rendered Mermaid diagram"]');

  test("a mermaid block draws its diagram in the preview's shadow root, its source closed behind Mermaid source", async () => {
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`Flow:\n\n${fence("sequenceDiagram\n  Alice->>Bob: Hi")}`}
      />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const [figure] = figuresIn(view.container);
      const diagram = diagramIn(figure);
      expect(diagram?.textContent).toContain("Alice");
      expect(diagram?.textContent).toContain("Hi");
      expect(figure.querySelector('[role="status"]')).toBeNull();
      const source = figure.querySelector<HTMLDetailsElement>("details.dispatch-mermaid-source");
      expect(source?.open).toBe(false);
      expect(source?.querySelector("summary")?.textContent).toBe("Mermaid source");
      expect(source?.querySelector("pre code")?.textContent).toContain("Alice->>Bob: Hi");
      expect(view.container).toHaveTextContent("Flow:");
    } finally {
      view.unmount();
    }
  });

  test("a source the renderer refuses shows the reason and its source open, and no diagram", async () => {
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`Broken:\n\n${fence("graph TD\n  A -->")}`}
      />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const [figure] = figuresIn(view.container);
      expect(figure.querySelector('[role="status"]')?.textContent).toMatch(
        /^Unable to render Mermaid diagram: Dangling Mermaid edge/
      );
      expect(figure.querySelector(".dispatch-mermaid-preview")).toBeNull();
      const source = figure.querySelector<HTMLDetailsElement>("details.dispatch-mermaid-source");
      expect(source?.open).toBe(true);
      expect(source?.querySelector("pre code")?.textContent).toContain("A -->");
    } finally {
      view.unmount();
    }
  });

  test("a dispatch reference in a diagram's label is neither linked nor resolved", async () => {
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={fence("sequenceDiagram\n  Alice->>Bob: see dispatch://CORE-1")}
        />
      )
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const diagram = diagramIn(figuresIn(view.container)[0]);
      expect(diagram?.textContent).toContain("dispatch://CORE-1");
      expect(diagram?.querySelector("a")).toBeNull();
      expect(view.container.querySelector("a")).toBeNull();
      expect(within(view.container).queryAllByRole("link")).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("a body ending in an unclosed mermaid fence keeps it as code until the fence closes", async () => {
    const done = fence("sequenceDiagram\n  Alice->>Bob: Hi");
    const streaming = "```mermaid\nsequenceDiagram\n  Carol->>Dave: Yo";
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`${done}\n${streaming}`} />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(diagramIn(figuresIn(view.container)[0])?.textContent).toContain("Alice");
      const open = view.container.querySelectorAll("pre");
      expect(open).toHaveLength(2);
      const code = open[1];
      expect(code).toHaveTextContent("Carol->>Dave: Yo");
      expect(code.closest("figure")).toBeNull();
      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`${done}\n${streaming}\n\`\`\`\n`} />
      );
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(2));
      expect(diagramIn(figuresIn(view.container)[1])?.textContent).toContain("Carol");
    } finally {
      view.unmount();
    }
  });

  test("a closed mermaid fence followed by a link reference definition draws its diagram", async () => {
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`${fence("sequenceDiagram\n  Alice->>Bob: Hi")}\n[spec]: https://example.com/spec\n`}
      />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(diagramIn(figuresIn(view.container)[0])?.textContent).toContain("Alice");
    } finally {
      view.unmount();
    }
  });

  test("a body ending in a line that cannot close its mermaid fence keeps it as code", async () => {
    const done = fence("sequenceDiagram\n  Alice->>Bob: Hi");
    for (const streaming of [
      "````mermaid\nsequenceDiagram\n  Carol->>Dave: Yo\n```",
      "```mermaid\nsequenceDiagram\n  Carol->>Dave: Yo\n~~~",
    ]) {
      resetMermaidDiagrams();
      const view = render(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`${done}\n${streaming}`} />
      );
      try {
        await waitFor(() => expect(figuresIn(view.container).length).toBeGreaterThan(0));
        expect(figuresIn(view.container)).toHaveLength(1);
        const code = view.container.querySelectorAll("pre")[1];
        expect(code?.textContent).toContain("Carol->>Dave: Yo");
        expect(code?.closest("figure")).toBeNull();
      } finally {
        view.unmount();
      }
    }
  });

  test("a mermaid fence still open inside a quote or a list item keeps it as code", async () => {
    const done = fence("sequenceDiagram\n  Alice->>Bob: Hi");
    for (const [streaming, closing] of [
      ["> ```mermaid\n> sequenceDiagram\n>   Carol->>Dave: Yo", "\n> ```\n"],
      ["- ```mermaid\n  sequenceDiagram\n    Carol->>Dave: Yo", "\n  ```\n"],
    ] as const) {
      resetMermaidDiagrams();
      const view = render(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`${done}\n${streaming}`} />
      );
      try {
        await waitFor(() => expect(figuresIn(view.container).length).toBeGreaterThan(0));
        expect(figuresIn(view.container)).toHaveLength(1);
        const code = view.container.querySelectorAll("pre")[1];
        expect(code?.textContent).toContain("Carol->>Dave: Yo");
        expect(code?.closest("figure")).toBeNull();
        view.rerender(
          <MarkdownBody taskComments={WHOLE_TEXT} markdown={`${done}\n${streaming}${closing}`} />
        );
        await waitFor(() => expect(figuresIn(view.container)).toHaveLength(2));
      } finally {
        view.unmount();
      }
    }
  });

  test("a mermaid fence still open inside a quote or a list item of a body with lone-CR line ends keeps it as code", async () => {
    const done = "```mermaid\rsequenceDiagram\r  Alice->>Bob: Hi\r```\r";
    for (const [streaming, closing] of [
      ["> ```mermaid\r> sequenceDiagram\r>   Carol->>Dave: Yo", "\r> ```\r"],
      ["- ```mermaid\r  sequenceDiagram\r    Carol->>Dave: Yo", "\r  ```\r"],
    ] as const) {
      resetMermaidDiagrams();
      const view = render(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Lead\r${done}\r${streaming}`} />
      );
      try {
        await waitFor(() => expect(figuresIn(view.container).length).toBeGreaterThan(0));
        expect(figuresIn(view.container)).toHaveLength(1);
        const code = view.container.querySelectorAll("pre")[1];
        expect(code?.textContent).toContain("Carol->>Dave: Yo");
        expect(code?.closest("figure")).toBeNull();
        view.rerender(
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={`Lead\r${done}\r${streaming}${closing}`}
          />
        );
        await waitFor(() => expect(figuresIn(view.container)).toHaveLength(2));
      } finally {
        view.unmount();
      }
    }
  });

  test("a mermaid block of a body with lone-CR line ends draws its diagram", async () => {
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={"Lead\r```mermaid\rsequenceDiagram\r  Alice->>Bob: Hi\r```\r"}
      />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(diagramIn(figuresIn(view.container)[0])?.textContent).toContain("Alice");
      expect(view.container.querySelector('[role="status"]')).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("a mermaid fence still open inside a typed callout keeps it as code while open and draws once closed", async () => {
    const done = fence("sequenceDiagram\n  Alice->>Bob: Hi");
    const streaming = ':::callout{kind="warning"}\n```mermaid\nsequenceDiagram\n  Carol->>Dave: Yo';
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`${done}\n${streaming}`} />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container).length).toBeGreaterThan(0));
      expect(figuresIn(view.container)).toHaveLength(1);
      const code = view.container.querySelectorAll("pre")[1];
      expect(code?.textContent).toContain("Carol->>Dave: Yo");
      expect(code?.closest('section[data-proof-block-type="callout"]')).not.toBeNull();
      expect(code?.closest("figure")).toBeNull();
      expect(FakeWorker.sent).toEqual(["sequenceDiagram\n  Alice->>Bob: Hi"]);
      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`${done}\n${streaming}\n\`\`\`\n:::\n`} />
      );
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(2));
      expect(diagramIn(figuresIn(view.container)[1])?.textContent).toContain("Carol");
    } finally {
      view.unmount();
    }
  });

  test("a body whose source changes or that unmounts before the worker answers draws only the newest source", async () => {
    await warmMarkdownRenderer();
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={fence("sequenceDiagram\n  Alice->>Bob: First")}
      />
    );
    const gone = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={fence("sequenceDiagram\n  Erin->>Finn: Gone")}
      />
    );
    const first = view.container.querySelector("pre");
    const gonePre = gone.container.querySelector("pre");
    try {
      expect(first?.textContent).toContain("First");
      expect(gonePre?.textContent).toContain("Gone");
      expect(figuresIn(view.container)).toHaveLength(0);
      gone.unmount();
      view.rerender(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={fence("sequenceDiagram\n  Carol->>Dave: Second")}
        />
      );
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(diagramIn(figuresIn(view.container)[0])?.textContent).toContain("Second");
      expect(FakeWorker.sent).toEqual(["sequenceDiagram\n  Carol->>Dave: Second"]);
      expect(first?.closest("figure")).toBeNull();
      expect(gonePre?.closest("figure")).toBeNull();
      expect(FakeWorker.created).toHaveLength(1);
    } finally {
      view.unmount();
    }
  });

  test("a source drawn before draws in the layout effect that paints its body", async () => {
    await warmMarkdownRenderer();
    const source = fence("sequenceDiagram\n  Alice->>Bob: Again");
    const first = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={source} />);
    try {
      await waitFor(() => expect(figuresIn(first.container)).toHaveLength(1));
    } finally {
      first.unmount();
    }
    const again = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Again:\n\n${source}`} />
    );
    try {
      expect(figuresIn(again.container)).toHaveLength(1);
      expect(diagramIn(figuresIn(again.container)[0])?.textContent).toContain("Again");
    } finally {
      again.unmount();
    }
  });

  const disclosureIn = (figure: Element): HTMLDetailsElement | null =>
    figure.querySelector<HTMLDetailsElement>("details.dispatch-mermaid-source");
  const openIn = (container: HTMLElement): (boolean | undefined)[] =>
    figuresIn(container).map((figure) => disclosureIn(figure)?.open);
  const clickTheSummary = async (user: UserEvent, figure: Element): Promise<void> => {
    const summary = disclosureIn(figure)?.querySelector("summary");
    if (summary == null) throw new Error("The drawn block has no Mermaid source summary.");
    await user.click(summary);
  };

  test("a source a reader opened is open again after the body is painted anew", async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Kept");
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Lead:\n\n${diagram}`} />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const first = disclosureIn(figuresIn(view.container)[0]);
      expect(first?.open).toBe(false);
      await clickTheSummary(user, figuresIn(view.container)[0]);
      expect(first?.open).toBe(true);
      await tick(10);

      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Lead, and more of it:\n\n${diagram}`} />
      );
      const repainted = disclosureIn(figuresIn(view.container)[0]);
      expect(repainted).not.toBe(first);
      expect(repainted?.open).toBe(true);
      expect(view.container).toHaveTextContent("Lead, and more of it:");
    } finally {
      realClock();
      view.unmount();
    }
  });

  test("a source a reader opened stays open when surrounding text changes", async () => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Retained");
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`Lead:\n\n${diagram}`}
        preservePaintedNodes
      />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const first = disclosureIn(figuresIn(view.container)[0]);
      expect(first?.open).toBe(false);
      await clickTheSummary(user, figuresIn(view.container)[0]);
      expect(first?.open).toBe(true);

      view.rerender(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Lead, and more of it:\n\n${diagram}`}
          preservePaintedNodes
        />
      );
      const repainted = disclosureIn(figuresIn(view.container)[0]);
      expect(repainted).toBe(first);
      expect(repainted?.open).toBe(true);
      expect(view.container).toHaveTextContent("Lead, and more of it:");
    } finally {
      view.unmount();
    }
  });

  test("releasing a read hold keeps an open Mermaid disclosure and its focused control", async () => {
    const user = userEvent.setup();
    const markdown = fence("sequenceDiagram\n  Alice->>Bob: Viewport entry");
    const draw = (held: boolean) => (
      <ReferenceReadsHeld.Provider value={held}>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </ReferenceReadsHeld.Provider>
    );
    const view = render(draw(false));
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const figure = figuresIn(view.container)[0];
      const details = disclosureIn(figure);
      if (details === null) throw new Error("missing Mermaid source disclosure");
      await clickTheSummary(user, figure);
      const control = document.createElement("button");
      control.textContent = "Inspect source";
      details.append(control);
      control.focus();
      expect(details.open).toBe(true);
      expect(control).toHaveFocus();
      view.rerender(draw(true));
      view.rerender(draw(false));
      expect(disclosureIn(figuresIn(view.container)[0]) === details).toBe(true);
      expect(details.open).toBe(true);
      expect(control).toHaveFocus();
    } finally {
      view.unmount();
    }
  });

  test("a source a reader opened is open again after the body is mounted afresh", async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Remounted");
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={diagram} />);
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      await clickTheSummary(user, figuresIn(view.container)[0]);
      await tick(10);
    } finally {
      realClock();
      view.unmount();
    }
    const again = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={diagram} />);
    try {
      expect(openIn(again.container)).toEqual([true]);
    } finally {
      again.unmount();
    }
  });

  test("an edited source draws closed, and the source the reader opened comes back open", async () => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const first = fence("sequenceDiagram\n  Alice->>Bob: First");
    const edited = fence("sequenceDiagram\n  Alice->>Bob: Edited");
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      await clickTheSummary(user, figuresIn(view.container)[0]);
      expect(openIn(view.container)).toEqual([true]);

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} />);
      await waitFor(() =>
        expect(diagramIn(figuresIn(view.container)[0] ?? view.container)?.textContent).toContain(
          "Edited"
        )
      );
      expect(openIn(view.container)).toEqual([false]);

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);
      expect(diagramIn(figuresIn(view.container)[0])?.textContent).toContain("First");
      expect(openIn(view.container)).toEqual([true]);
    } finally {
      view.unmount();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a refused source draws open whatever the reader does, and takes no room from their openings", async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const sources = Array.from(
      { length: 32 },
      (_, index) => `sequenceDiagram\n  A${index}->>Bob: Hi`
    );
    const filling = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={sources.map(fence).join("\n")} />
    );
    try {
      await waitFor(() => expect(figuresIn(filling.container)).toHaveLength(32));
      for (const figure of figuresIn(filling.container)) await clickTheSummary(user, figure);
      expect(openIn(filling.container)).toEqual(sources.map(() => true));
      await tick(10);
    } finally {
      filling.unmount();
    }
    const beside = `${fence(sources[0])}\n${fence("graph TD\n  A -->")}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={`Lead:\n\n${beside}`} />);
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(2));
      expect(figuresIn(view.container)[1].querySelector('[role="status"]')?.textContent).toMatch(
        /^Unable to render Mermaid diagram: Dangling Mermaid edge/
      );
      expect(openIn(view.container)).toEqual([true, true]);

      await clickTheSummary(user, figuresIn(view.container)[1]);
      expect(openIn(view.container)).toEqual([true, false]);
      await tick(10);
      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Lead, and more of it:\n\n${beside}`} />
      );
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(2));
      expect(openIn(view.container)).toEqual([true, true]);
    } finally {
      realClock();
      view.unmount();
    }
  });

  test("a source the reader opens is open in a body painted anew inside their own click", async () => {
    await warmMarkdownRenderer();
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Same task");
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Lead:\n\n${diagram}`} />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const first = disclosureIn(figuresIn(view.container)[0]);
      const summary = first?.querySelector("summary");
      if (summary == null) throw new Error("The drawn block has no Mermaid source summary.");
      summary.addEventListener("click", () => {
        view.rerender(
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={`Lead, and more of it:\n\n${diagram}`}
          />
        );
      });
      summary.click();
      const repainted = disclosureIn(figuresIn(view.container)[0]);
      expect(repainted).not.toBe(first);
      expect(repainted?.open).toBe(true);
    } finally {
      view.unmount();
    }
  });

  test("a source the code opens, with no click of the reader's, is open in a body painted anew", async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Opened by the code");
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Lead:\n\n${diagram}`} />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const first = disclosureIn(figuresIn(view.container)[0]);
      if (first == null) throw new Error("The drawn block has no Mermaid source disclosure.");
      expect(first.open).toBe(false);
      first.open = true;
      await tick(10);

      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Lead, and more of it:\n\n${diagram}`} />
      );
      const repainted = disclosureIn(figuresIn(view.container)[0]);
      expect(repainted).not.toBe(first);
      expect(repainted?.open).toBe(true);
    } finally {
      realClock();
      view.unmount();
    }
  });

  test("a source the worker has not drawn within the time limit is refused, and a fresh worker draws the next", async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    resetMermaidDiagrams(50);
    const draw = spyOn(mermaidRenderer, "renderMermaidMarkup");
    FakeWorker.answer = (request) =>
      request.source.includes("Stuck") ? undefined : answerMermaidRequest(request);
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`Big:\n\n${fence("sequenceDiagram\n  Stuck->>Bob: Hi")}`}
      />
    );
    try {
      await turnsUntil(
        "the stuck source to be posted to the worker",
        () => FakeWorker.sent.some((sent) => sent.includes("Stuck")),
        { each: () => act(() => jest.advanceTimersByTime(1)) }
      );
      await tick(48, 1);
      expect(FakeWorker.created.map((worker) => worker.terminated)).toEqual([false]);
      expect(figuresIn(view.container)).toEqual([]);
      await tick(0);
      expect(FakeWorker.created.map((worker) => worker.terminated)).toEqual([true]);
      expect(figuresIn(view.container)).toHaveLength(1);
      const [figure] = figuresIn(view.container);
      expect(figure.querySelector('[role="status"]')?.textContent).toBe(
        "Unable to render Mermaid diagram: it did not finish within 0.05 seconds"
      );
      expect(figure.querySelector(".dispatch-mermaid-preview")).toBeNull();
      const source = figure.querySelector<HTMLDetailsElement>("details.dispatch-mermaid-source");
      expect(source?.open).toBe(true);
      expect(source?.querySelector("pre code")?.textContent).toContain("Stuck->>Bob: Hi");

      view.rerender(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={fence("sequenceDiagram\n  Alice->>Bob: After")}
        />
      );
      await waitFor(() =>
        expect(diagramIn(figuresIn(view.container)[0])?.textContent).toContain("After")
      );
      expect(FakeWorker.created.map((worker) => worker.terminated)).toEqual([true, false]);
      const drawn = draw.mock.calls.map(([drawnSource]) => drawnSource);
      expect(drawn.some((drawnSource) => drawnSource.includes("After"))).toBe(true);
      expect(drawn.some((drawnSource) => drawnSource.includes("Stuck"))).toBe(false);
    } finally {
      draw.mockRestore();
      realClock();
      view.unmount();
    }
  });

  test("a worker that loads slower than the time limit still draws: the limit starts when the worker is ready", async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    resetMermaidDiagrams(50);
    FakeWorker.readyDelayMs = 150;
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`Slow:\n\n${fence("sequenceDiagram\n  Alice->>Bob: Loaded")}`}
      />
    );
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      const [figure] = figuresIn(view.container);
      expect(figure.querySelector('[role="status"]')?.textContent).toBeUndefined();
      expect(diagramIn(figure)?.textContent).toContain("Loaded");
      expect(FakeWorker.created.map((worker) => worker.terminated)).toEqual([false]);
    } finally {
      realClock();
      view.unmount();
    }
  });

  test("a source no body still waits for is never sent to the worker", async () => {
    await warmMarkdownRenderer();
    resetMermaidDiagrams(60_000);
    const sent: string[] = [];
    FakeWorker.answer = (request) => {
      sent.push(request.source);
      return request.source.includes("Stuck") ? undefined : answerMermaidRequest(request);
    };
    const left = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`${fence("sequenceDiagram\n  Stuck->>Bob: Hi")}\n${fence("sequenceDiagram\n  Gone->>Bob: Hi")}`}
      />
    );
    try {
      await waitFor(() => expect(sent.some((source) => source.includes("Stuck"))).toBe(true));
    } finally {
      left.unmount();
    }
    const next = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={fence("sequenceDiagram\n  Alice->>Bob: Next")}
      />
    );
    try {
      await waitFor(() =>
        expect(diagramIn(figuresIn(next.container)[0] ?? next.container)?.textContent).toContain(
          "Next"
        )
      );
      expect(sent.some((source) => source.includes("Gone"))).toBe(false);
    } finally {
      next.unmount();
    }
  });

  test("a body re-painted while the worker draws its source neither stops the worker nor sends the source again", async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    resetMermaidDiagrams(60_000);
    const sent: MermaidRequest[] = [];
    FakeWorker.answer = (request) => {
      sent.push(request);
      return undefined;
    };
    const listeners: ((event: unknown) => void)[] = [];
    class HeldWorker extends FakeWorker {
      override addEventListener(type: string, listener: (event: unknown) => void): void {
        super.addEventListener(type, listener);
        if (type === "message") listeners.push(listener);
      }
    }
    globalThis.Worker = HeldWorker as unknown as typeof Worker;
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Streamed");
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={diagram} />);
    try {
      await waitFor(() => expect(sent).toHaveLength(1));
      for (const after of ["More", "More text", "More text after it"]) {
        view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={`${diagram}\n${after}`} />);
        await tick(10);
      }
      expect(FakeWorker.created.map((worker) => worker.terminated)).toEqual([false]);
      expect(sent).toHaveLength(1);
      expect(figuresIn(view.container)).toHaveLength(0);

      for (const listener of listeners) listener({ data: answerMermaidRequest(sent[0]) });
      await waitFor(() =>
        expect(diagramIn(figuresIn(view.container)[0] ?? view.container)?.textContent).toContain(
          "Streamed"
        )
      );
      expect(view.container).toHaveTextContent("More text after it");
      expect(sent).toHaveLength(1);
    } finally {
      realClock();
      view.unmount();
    }
  });

  test("unmounting the only body whose source the worker is drawing stops the worker, caches nothing, and a fresh worker draws the next", async () => {
    await warmMarkdownRenderer();
    resetMermaidDiagrams(60_000);
    const sent: string[] = [];
    FakeWorker.answer = (request) => {
      sent.push(request.source);
      return request.source.includes("Stuck") ? undefined : answerMermaidRequest(request);
    };
    const stuck = fence("sequenceDiagram\n  Stuck->>Bob: Hi");
    const left = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={stuck} />);
    try {
      await waitFor(() => expect(sent).toHaveLength(1));
    } finally {
      left.unmount();
    }
    const next = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={fence("sequenceDiagram\n  Alice->>Bob: Next")}
      />
    );
    try {
      await waitFor(() =>
        expect(diagramIn(figuresIn(next.container)[0] ?? next.container)?.textContent).toContain(
          "Next"
        )
      );
      expect(FakeWorker.created.map((worker) => worker.terminated)).toEqual([true, false]);
    } finally {
      next.unmount();
    }
    const back = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={stuck} />);
    try {
      expect(figuresIn(back.container)).toHaveLength(0);
      await waitFor(() =>
        expect(sent.filter((source) => source.includes("Stuck"))).toHaveLength(2)
      );
    } finally {
      back.unmount();
    }
  });

  test("a worker that fails to start leaves every block as code, logs once, and is tried again once the window is online", async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    FakeWorker.startFails = true;
    const logged = quietConsoleError();
    const failures = () =>
      logged.mock.calls.filter(
        ([message]) => typeof message === "string" && message.startsWith("Showing Mermaid source")
      );
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={fence("sequenceDiagram\n  Alice->>Bob: One")}
      />
    );
    try {
      await waitFor(() => expect(failures()).toHaveLength(1));
      for (const word of ["Two", "Three", "Four"]) {
        view.rerender(
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={fence(`sequenceDiagram\n  Alice->>Bob: ${word}`)}
          />
        );
        await tick(10);
      }
      expect(failures()).toHaveLength(1);
      expect(FakeWorker.created).toHaveLength(1);
      expect(figuresIn(view.container)).toHaveLength(0);
      expect(view.container.querySelector("pre code")?.textContent).toContain("Four");

      FakeWorker.startFails = false;
      window.dispatchEvent(new Event("online"));
      view.rerender(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={fence("sequenceDiagram\n  Alice->>Bob: Five")}
        />
      );
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(diagramIn(figuresIn(view.container)[0])?.textContent).toContain("Five");
      expect(FakeWorker.created).toHaveLength(2);
      expect(failures()).toHaveLength(1);
    } finally {
      realClock();
      logged.mockRestore();
      view.unmount();
    }
  });

  const pendingIn = (container: HTMLElement): string[] =>
    [...container.querySelectorAll(`[${MERMAID_PENDING_ATTRIBUTE}]`)].map(
      (block) => block.localName
    );
  const inResult = (body: ReactNode): ReactNode => (
    <InboxOpenPaintScope threadId="thread-1">{body}</InboxOpenPaintScope>
  );

  test("in an Inbox result, a block whose diagram is still to come is marked pending until the diagram draws, and one drawn from the cache is not", async () => {
    const sent: MermaidRequest[] = [];
    FakeWorker.answer = (request) => {
      sent.push(request);
      return undefined;
    };
    const listeners: ((event: unknown) => void)[] = [];
    class HeldWorker extends FakeWorker {
      override addEventListener(type: string, listener: (event: unknown) => void): void {
        super.addEventListener(type, listener);
        if (type === "message") listeners.push(listener);
      }
    }
    globalThis.Worker = HeldWorker as unknown as typeof Worker;
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Held");
    const view = render(inResult(<MarkdownBody taskComments={WHOLE_TEXT} markdown={diagram} />));
    try {
      await waitFor(() => expect(sent).toHaveLength(1));
      expect(pendingIn(view.container)).toEqual(["pre"]);
      for (const listener of listeners) listener({ data: answerMermaidRequest(sent[0]) });
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(pendingIn(view.container)).toEqual([]);
    } finally {
      view.unmount();
    }
    const cached = render(inResult(<MarkdownBody taskComments={WHOLE_TEXT} markdown={diagram} />));
    try {
      expect(figuresIn(cached.container)).toHaveLength(1);
      expect(pendingIn(cached.container)).toEqual([]);
    } finally {
      cached.unmount();
    }
  });

  test("in an Inbox result, a block whose renderer fails stays code and is no longer marked pending", async () => {
    FakeWorker.answer = () => undefined;
    const logged = quietConsoleError();
    const view = render(
      inResult(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={fence("sequenceDiagram\n  Alice->>Bob: Failed")}
        />
      )
    );
    try {
      await waitFor(() => expect(FakeWorker.sent).toHaveLength(1));
      expect(pendingIn(view.container)).toEqual(["pre"]);
      FakeWorker.created[0]?.fail();
      expect(pendingIn(view.container)).toEqual([]);
      expect(figuresIn(view.container)).toEqual([]);
      expect(view.container.querySelector("pre code")?.textContent).toContain("Failed");
    } finally {
      logged.mockRestore();
      view.unmount();
    }
  });

  test("in an Inbox result, a block a repaint keeps while its fence opens again is no longer marked pending", async () => {
    FakeWorker.answer = () => undefined;
    const source = "sequenceDiagram\n  Alice->>Bob: Streamed";
    const view = render(
      inResult(
        <MarkdownBody preservePaintedNodes taskComments={WHOLE_TEXT} markdown={fence(source)} />
      )
    );
    try {
      await waitFor(() => expect(FakeWorker.sent).toHaveLength(1));
      const block = view.container.querySelector(`pre[${MERMAID_PENDING_ATTRIBUTE}]`);
      expect(block, "cannot decide: the block was not waiting for its diagram").not.toBeNull();
      view.rerender(
        inResult(
          <MarkdownBody
            preservePaintedNodes
            taskComments={WHOLE_TEXT}
            markdown={`\`\`\`mermaid\n${source}\n`}
          />
        )
      );
      await waitFor(() => expect(pendingIn(view.container)).toEqual([]));
      expect(
        view.container.querySelector("pre") === block,
        "cannot decide: the repaint drew the block anew"
      ).toBe(true);
    } finally {
      view.unmount();
    }
  });

  test("in an Inbox result selected again, a diagram still drawing keeps its worker, which draws it into the new block", async () => {
    const sent: MermaidRequest[] = [];
    FakeWorker.answer = (request) => {
      sent.push(request);
      return undefined;
    };
    class HeldWorker extends FakeWorker {
      readonly heard: ((event: unknown) => void)[] = [];
      override addEventListener(type: string, listener: (event: unknown) => void): void {
        super.addEventListener(type, listener);
        if (type === "message") this.heard.push(listener);
      }
    }
    globalThis.Worker = HeldWorker as unknown as typeof Worker;
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Reselected");
    const draw = (generation: string) => (
      <InboxOpenGenerationContext value={generation}>
        {inResult(<MarkdownBody markdown={diagram} taskComments={WHOLE_TEXT} />)}
      </InboxOpenGenerationContext>
    );
    const view = render(draw("1"));
    try {
      await waitFor(() => expect(sent).toHaveLength(1));
      const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
      const shown = body.querySelector("pre");
      view.rerender(draw("2"));
      await waitFor(() => {
        expect(body).not.toHaveAttribute("data-markdown-pending");
        expect(body.querySelector("pre") === shown).toBe(false);
      });
      await act(async () => {});
      expect(FakeWorker.created.map((worker) => worker.terminated)).toEqual([false]);
      expect(sent).toHaveLength(1);
      const [worker] = FakeWorker.created as HeldWorker[];
      act(() => {
        for (const listener of worker?.heard ?? []) {
          listener({ data: answerMermaidRequest(sent[0] as MermaidRequest) });
        }
      });
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(figuresIn(view.container)[0]?.contains(body.querySelector("pre"))).toBe(true);
    } finally {
      view.unmount();
    }
  });

  test("in an Inbox result selected again whose rebuild fails, the diagram held for its blocks is let go", async () => {
    FakeWorker.answer = () => undefined;
    const diagram = fence("sequenceDiagram\n  Alice->>Bob: Let go");
    const draw = (generation: string) => (
      <InboxOpenGenerationContext value={generation}>
        {inResult(<MarkdownBody markdown={diagram} taskComments={WHOLE_TEXT} />)}
      </InboxOpenGenerationContext>
    );
    const view = render(draw("1"));
    const highlighter = spyOn(codeHighlighting, "drawCodeHighlights");
    let tasks: PageTasks | undefined;
    try {
      await waitFor(() => expect(FakeWorker.sent).toHaveLength(1));
      highlighter.mockImplementation(() => {
        throw new Error("The highlighter failed.");
      });
      tasks = pageTasks(() => {});
      view.rerender(draw("2"));
      expect(() => tasks?.until(() => false)).toThrow("The highlighter failed.");
      tasks.restore();
      tasks = undefined;
      await act(async () => {});
      expect(FakeWorker.created.map((worker) => worker.terminated)).toEqual([true]);
    } finally {
      tasks?.restore();
      highlighter.mockRestore();
      view.unmount();
    }
  });

  const markedBody = (source: string): ReactNode => (
    <MarkdownBody
      elementTiming="agent-live-content"
      markdown={fence(source)}
      taskComments={WHOLE_TEXT}
    />
  );
  const bodyOf = (container: HTMLElement): string | undefined =>
    container
      .querySelector(".dispatch-markdown")
      ?.innerHTML.replaceAll(/ data-block-id="[^"]*"/g, "");

  test("outside an Inbox scope, a drawn diagram's summary carries none of its source's elementtiming", async () => {
    const view = render(markedBody("sequenceDiagram\n  Alice->>Bob: Hi"));
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(bodyOf(view.container)).toBe(
        `<figure class="dispatch-mermaid"><div class="dispatch-mermaid-preview"></div>` +
          `<details class="dispatch-mermaid-source"><summary>Mermaid source</summary>` +
          `<pre data-language="mermaid" elementtiming="agent-live-content">` +
          `<code>sequenceDiagram\n  Alice-&gt;&gt;Bob: Hi</code></pre></details></figure>`
      );
    } finally {
      view.unmount();
    }
  });

  test("outside an Inbox scope, a refused diagram's reason and summary carry none of its source's elementtiming", async () => {
    const view = render(markedBody("graph TD\n  A -->"));
    try {
      await waitFor(() => expect(figuresIn(view.container)).toHaveLength(1));
      expect(bodyOf(view.container)).toBe(
        `<figure class="dispatch-mermaid">` +
          `<p role="status" class="text-danger">Unable to render Mermaid diagram: Dangling Mermaid edge: "A --&gt;"</p>` +
          `<details class="dispatch-mermaid-source" open=""><summary>Mermaid source</summary>` +
          `<pre data-language="mermaid" elementtiming="agent-live-content">` +
          `<code>graph TD\n  A --&gt;</code></pre></details></figure>`
      );
    } finally {
      view.unmount();
    }
  });

  test("outside an Inbox scope, a block with no renderer settles as its code, marked as it was painted", async () => {
    FakeWorker.startFails = true;
    const logged = quietConsoleError();
    const view = render(markedBody("sequenceDiagram\n  Alice->>Bob: Never"));
    try {
      await waitFor(() => expect(FakeWorker.created).toHaveLength(1));
      await settled("the failed renderer to clear the queue", mermaidDrawsSettled());
      expect(logged).toHaveBeenCalledTimes(1);
      expect(bodyOf(view.container)).toBe(
        `<pre data-language="mermaid" elementtiming="agent-live-content">` +
          `<code>sequenceDiagram\n  Alice-&gt;&gt;Bob: Never</code></pre>`
      );
    } finally {
      logged.mockRestore();
      view.unmount();
    }
  });

  describe("requestMermaidDrawing", () => {
    test("a cached source draws inside the call, and is not sent again", async () => {
      const source = "sequenceDiagram\n  Alice->>Bob: Cached";
      const first: MermaidDrawing[] = [];
      requestMermaidDrawing(source, (drawing) => first.push(drawing));
      await waitFor(() => expect(first).toHaveLength(1));
      const again: MermaidDrawing[] = [];
      requestMermaidDrawing(source, (drawing) => again.push(drawing));
      expect(again).toHaveLength(1);
      expect(again[0]).toBe(first[0]);
      expect(FakeWorker.sent).toEqual([source]);
    });

    test("a cancel before the answer means its draw never runs, and a source no one else waits for is never sent", async () => {
      const shared = "sequenceDiagram\n  Alice->>Bob: Shared";
      const alone = "sequenceDiagram\n  Erin->>Finn: Alone";
      const drawn: string[] = [];
      const cancelShared = requestMermaidDrawing(shared, () => drawn.push("shared, cancelled"));
      requestMermaidDrawing(shared, () => drawn.push("shared, kept"));
      const cancelAlone = requestMermaidDrawing(alone, () => drawn.push("alone, cancelled"));
      cancelShared();
      cancelAlone();
      await waitFor(() => expect(drawn).toContain("shared, kept"));
      await mermaidDrawsSettled();
      expect(drawn).toEqual(["shared, kept"]);
      expect(FakeWorker.sent).toEqual([shared]);
    });

    test("while the renderer is failed an uncached source draws unavailable inside the call and is not queued", async () => {
      FakeWorker.startFails = true;
      const logged = quietConsoleError();
      try {
        requestMermaidDrawing("sequenceDiagram\n  Alice->>Bob: Before", () => {});
        await waitFor(() => expect(logged).toHaveBeenCalledTimes(1));
        const failedDraws: MermaidDrawing[] = [];
        requestMermaidDrawing("sequenceDiagram\n  Alice->>Bob: Failed", (drawing) =>
          failedDraws.push(drawing)
        );
        expect(failedDraws).toEqual([{ unavailable: true }]);
        expect(FakeWorker.created).toHaveLength(1);

        FakeWorker.startFails = false;
        window.dispatchEvent(new Event("online"));
        const after = "sequenceDiagram\n  Alice->>Bob: After";
        const afterDraws: MermaidDrawing[] = [];
        requestMermaidDrawing(after, (drawing) => afterDraws.push(drawing));
        await waitFor(() => expect(afterDraws).toHaveLength(1));
        await mermaidDrawsSettled();
        expect(afterDraws[0] !== undefined && "svg" in afterDraws[0]).toBe(true);
        expect(failedDraws).toHaveLength(1);
        expect(FakeWorker.sent).toEqual([after]);
        expect(FakeWorker.created).toHaveLength(2);
      } finally {
        logged.mockRestore();
      }
    });

    test("every draw waiting on a worker that fails draws unavailable, once", async () => {
      FakeWorker.answer = () => undefined;
      const logged = quietConsoleError();
      try {
        const drawn: string[] = [];
        const record = (label: string) => (drawing: MermaidDrawing) =>
          drawn.push(`${label}: ${JSON.stringify(drawing)}`);
        const inFlight = "sequenceDiagram\n  Alice->>Bob: In flight";
        requestMermaidDrawing(inFlight, record("first"));
        const cancelSecond = requestMermaidDrawing(inFlight, record("second"));
        requestMermaidDrawing("sequenceDiagram\n  Carol->>Dave: Queued", record("queued"));
        await waitFor(() => expect(FakeWorker.sent).toEqual([inFlight]));

        FakeWorker.created[0]?.fail();
        expect(drawn).toEqual([
          'first: {"unavailable":true}',
          'second: {"unavailable":true}',
          'queued: {"unavailable":true}',
        ]);
        expect(logged).toHaveBeenCalledTimes(1);
        cancelSecond();
        await mermaidDrawsSettled();
        expect(drawn).toHaveLength(3);
      } finally {
        logged.mockRestore();
      }
    });

    test("a source written with CRLF, lone CR or LF line ends is one request and one cache entry", async () => {
      const drawn: MermaidDrawing[] = [];
      requestMermaidDrawing("sequenceDiagram\r\n  Alice->>Bob: Ends", (drawing) =>
        drawn.push(drawing)
      );
      requestMermaidDrawing("sequenceDiagram\n  Alice->>Bob: Ends", (drawing) =>
        drawn.push(drawing)
      );
      await waitFor(() => expect(drawn).toHaveLength(2));
      expect(drawn[1]).toBe(drawn[0]);
      expect(FakeWorker.sent).toEqual(["sequenceDiagram\n  Alice->>Bob: Ends"]);
      requestMermaidDrawing("sequenceDiagram\r  Alice->>Bob: Ends", (drawing) =>
        drawn.push(drawing)
      );
      expect(drawn).toHaveLength(3);
      expect(drawn[2]).toBe(drawn[0]);
    });
  });

  describe("mermaidDrawsSettled", () => {
    test("resolves at once when no source is waiting", async () => {
      let resolved = false;
      void mermaidDrawsSettled().then(() => {
        resolved = true;
      });
      await Promise.resolve();
      expect(resolved).toBe(true);
      expect(FakeWorker.created).toHaveLength(0);
    });

    test("resolves only after the last waiting source is answered, not after the first", async () => {
      const events: string[] = [];
      requestMermaidDrawing("sequenceDiagram\n  Alice->>Bob: First", () => events.push("first"));
      requestMermaidDrawing("sequenceDiagram\n  Carol->>Dave: Second", () => events.push("second"));
      await settled(
        "the draws to settle once both waiting sources are answered",
        mermaidDrawsSettled().then(() => {
          events.push("settled");
        })
      );
      expect(events).toEqual(["first", "second", "settled"]);
    });

    test("resolves once a failed renderer clears the queue", async () => {
      FakeWorker.startFails = true;
      const logged = quietConsoleError();
      try {
        const drawn: MermaidDrawing[] = [];
        requestMermaidDrawing("sequenceDiagram\n  Alice->>Bob: Never", (drawing) =>
          drawn.push(drawing)
        );
        await settled(
          "the draws to settle once the failed renderer clears the queue",
          mermaidDrawsSettled()
        );
        expect(logged).toHaveBeenCalledTimes(1);
        expect(drawn).toEqual([{ unavailable: true }]);
      } finally {
        logged.mockRestore();
      }
    });
  });
});
