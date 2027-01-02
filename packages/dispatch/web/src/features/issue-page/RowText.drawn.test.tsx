import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { type GraphReferences, ID_AMBIGUOUS } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { countEngineParses, displayTree, type EngineParses } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { statesOf } from "../../__tests__/registry-states";
import { architectureTree } from "../../__tests__/search-fixture";
import { ApiError, api } from "../../api/client";
import { artifactVersionUrl } from "../artifacts/version-address";
import { LinkClickHost } from "../refs/link-open";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { resetMermaidDiagrams } from "../refs/mermaid-diagrams";
import { answerMermaidRequest, type MermaidRequest } from "../refs/mermaid-render.worker";
import {
  NOTHING_PUBLISHED,
  type PublishedReferences,
  ReferenceNamesProvider,
} from "../refs/reference-names";
import { useKeymapScope } from "../shell/keymap";
import { issueTree, node } from "./decisions-filter/decisions-fixtures";
import { IssueTree } from "./IssueTree";
import { NODE_REFERENCES_WORDS, PRESET_NAMES } from "./page-words";
import { Publisher, publishedNames } from "./projection-fixture";
import { RowText } from "./RowText";
import { AppProviders } from "./slots/stage-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

const MARKED_LINK = "[the **HTTP** rule](https://example.com/x)";

const MARKED_REFERENCE = "[the **spec** rule](dispatch://CORE-1/spec)";

const OLD_DOWNLOAD =
  "[the file](/api/v1/issues/CORE-1/artifacts/shot-png/versions/1?download=true)";

function Place(): ReactNode {
  const { pathname, search } = useLocation();
  return <output aria-label="Address">{`${pathname}${search}`}</output>;
}

function drawComment(text: string): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const root = issueTree([
    node({
      author: { id: "alice", kind: "user" },
      id: "comment-1",
      text,
      tree: displayTree(text),
      type: "comment",
    }),
  ]);
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <IssueScope />
        <LinkClickHost />
        <Place />
        <IssueTree
          artifacts={new Map()}
          context={new Set()}
          filtering={false}
          focusReveal={false}
          holdsEscape={false}
          isClosed={false}
          onEditing={() => {}}
          published={NOTHING_PUBLISHED}
          reveal={undefined}
          root={root}
          rootRow
        />
      </AppProviders>
    </MemoryRouter>
  );
}

function commentRow(view: RenderResult): Promise<HTMLElement> {
  return waitFor(() => {
    const drawn = view.container.querySelector<HTMLElement>(
      '[data-node-row][data-node-id="comment-1"]'
    );
    expect(drawn?.querySelector("a[href]"), "the comment's row drew no link").not.toBeNull();
    return drawn as HTMLElement;
  });
}

test("a row's marked link is one stop of the f key", async () => {
  const user = userEvent.setup();
  const view = drawComment(MARKED_LINK);
  try {
    const row = await commentRow(view);
    act(() => row.focus());
    const stops: Element[] = [];
    for (let press = 0; press < 10; press += 1) {
      await user.keyboard("f");
      const on = document.activeElement;
      if (on === null || stops.includes(on)) break;
      stops.push(on);
    }
    expect(
      stops
        .filter((stop) => stop.getAttribute("href") === "https://example.com/x")
        .map((stop) => stop.textContent),
      `\`f\` stopped on ${stops.map((stop) => stop.outerHTML).join(", ")}`
    ).toEqual(["the HTTP rule"]);
  } finally {
    view.unmount();
  }
});

test("a click on a link stored at an old download address downloads the file and leaves the page open", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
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
    status: "in_progress",
    title: "Core one",
  });
  const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
  const view = drawComment(OLD_DOWNLOAD);
  try {
    const row = within(await commentRow(view));
    await userEvent.setup().click(row.getByRole("link", { name: "the file" }));
    expect(view.getByRole("status", { name: "Address" }).textContent).toBe("/");
    await waitFor(() =>
      expect(assign.mock.calls).toEqual([[artifactVersionUrl("shot", 1, { download: true })]])
    );
  } finally {
    view.unmount();
    assign.mockRestore();
    getIssueSummary.mockRestore();
  }
});

class DiagramWorker extends EventTarget {
  constructor() {
    super();
    setTimeout(() => this.reply({ ready: true }), 0);
  }

  postMessage(request: MermaidRequest): void {
    setTimeout(() => this.reply(answerMermaidRequest(request)), 0);
  }

  terminate(): void {}

  private reply(data: unknown): void {
    this.dispatchEvent(new MessageEvent("message", { data }));
  }
}

test("a row's diagram gives its Mermaid source line no tab stop, and the f key reaches it", async () => {
  const pageWorker = Object.getOwnPropertyDescriptor(globalThis, "Worker");
  Object.defineProperty(globalThis, "Worker", { configurable: true, value: DiagramWorker });
  resetMermaidDiagrams();
  const user = userEvent.setup();
  const view = drawComment(
    `See ${MARKED_LINK}.\n\n\`\`\`mermaid\ngraph TD\n  Start --> Finish\n\`\`\`\n`
  );
  try {
    const row = await commentRow(view);
    const source = await waitFor(() => {
      const drawn = row.querySelector<HTMLElement>("figure.dispatch-mermaid summary");
      expect(drawn?.textContent, "the row drew no diagram").toBe("Mermaid source");
      return drawn;
    });
    await waitFor(() =>
      expect(source?.getAttribute("tabindex"), "the source line keeps its tab stop").toBe("-1")
    );
    act(() => row.focus());
    await user.keyboard("f");
    expect(document.activeElement?.getAttribute("href")).toBe("https://example.com/x");
    await user.keyboard("f");
    expect(document.activeElement, "`f` after the link did not reach the source line").toBe(source);
    await user.keyboard("{Escape}");
    expect(document.activeElement, "Escape did not give the row back").toBe(row);
  } finally {
    view.unmount();
    resetMermaidDiagrams();
    if (pageWorker === undefined) Reflect.deleteProperty(globalThis, "Worker");
    else Object.defineProperty(globalThis, "Worker", pageWorker);
  }
});

test("a row's reference link whose words carry a mark keeps all its words", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const view = drawComment(MARKED_REFERENCE);
  try {
    const row = await commentRow(view);
    await waitFor(() =>
      expect(
        row.querySelector("[data-node-words]")?.textContent,
        `the row drew its words as ${row.querySelector("[data-node-words]")?.innerHTML}`
      ).toBe("the spec rule")
    );
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

test("a row's marked reference link is one stop of the f key", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const user = userEvent.setup();
  const view = drawComment(MARKED_REFERENCE);
  try {
    const row = await commentRow(view);
    await waitFor(() =>
      expect(row.querySelector("[data-dispatch-ref]")?.getAttribute("href")).toBe(
        "/issues/CORE-1/spec"
      )
    );
    act(() => row.focus());
    const stops: Element[] = [];
    for (let press = 0; press < 10; press += 1) {
      await user.keyboard("f");
      const on = document.activeElement;
      if (on === null || stops.includes(on)) break;
      stops.push(on);
    }
    expect(
      stops
        .filter((stop) => stop.getAttribute("href") === "/issues/CORE-1/spec")
        .map((stop) => stop.textContent),
      `\`f\` stopped on ${stops.map((stop) => stop.outerHTML).join(", ")}`
    ).toEqual(["the spec rule"]);
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

function renderRowText(row: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const wrap = (children: ReactNode) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(wrap(row));
  return {
    rerender: (next: ReactNode) => view.rerender(wrap(next)),
    unmount: () => {
      view.unmount();
      client.clear();
    },
    view,
  };
}

test("a row drawn from the page's parse keeps its body container when a server tree arrives", async () => {
  const markdown = "Read [the plan](https://example.com/plan) and keep **every word**.";
  const tree = displayTree(markdown);
  expect(tree, "the engine refused the row's words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={markdown} tabStops />);
  let parses: EngineParses | undefined;
  try {
    const body = await waitFor(() => {
      const element = drawn.view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(element?.querySelector("strong")?.textContent).toBe("every word");
      return element as HTMLElement;
    });
    const links = () =>
      [...body.querySelectorAll("a[href]")].map((link) => [
        link.textContent,
        link.getAttribute("href"),
      ]);
    expect(body.textContent).toBe("Read the plan and keep every word.");
    expect(links()).toEqual([["the plan", "https://example.com/plan"]]);

    parses = countEngineParses();
    await act(async () => {
      drawn.rerender(<RowText markdown={markdown} tabStops tree={tree} />);
    });
    expect(drawn.view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(parses.count(), "the row parsed when given a server tree").toBe(0);
    expect(body.querySelector("strong")?.textContent).toBe("every word");
    expect(body.textContent).toBe("Read the plan and keep every word.");
    expect(links()).toEqual([["the plan", "https://example.com/plan"]]);
  } finally {
    parses?.restore();
    drawn.unmount();
  }
});

test("unchanged excerpt markdown receiving a richer server tree draws the server tree in place", async () => {
  const excerpt = "Read the plan";
  const serverMarkdown = "Read [the plan](https://example.com/plan) and keep **every word**.";
  const serverTree = displayTree(serverMarkdown);
  expect(serverTree, "the engine refused the server words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={excerpt} tabStops />);
  let parses: EngineParses | undefined;
  try {
    const body = await waitFor(() => {
      const element = drawn.view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(element?.textContent).toBe("Read the plan");
      return element as HTMLElement;
    });
    expect(body.querySelector("a[href]")).toBeNull();

    parses = countEngineParses();
    await act(async () => {
      drawn.rerender(<RowText markdown={excerpt} tabStops tree={serverTree} />);
    });
    expect(drawn.view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(parses.count(), "the row parsed when given a server tree").toBe(0);
    expect(body.querySelector("strong")?.textContent).toBe("every word");
    expect(body.querySelector("a[href]")?.getAttribute("href")).toBe("https://example.com/plan");
  } finally {
    parses?.restore();
    drawn.unmount();
  }
});

const CITING = "dispatch://CORE-1/spec#b-r1";

const CITING_GONE = "dispatch://CORE-1/spec#b-r9";

const CITING_ISSUE = "dispatch://CORE-9";

const CITING_SHORT = "dispatch://CORE-1/spec#b-2a7f1c90";

test("a row draws no address while the page reads its names, and keeps one that names nothing", async () => {
  const text = `Shapes ${CITING} and ${CITING_GONE}.`;
  const page = (published: PublishedReferences, row?: ReactNode) => (
    <>
      <Publisher published={published} />
      {row}
    </>
  );
  const row = (
    <RowText
      markdown={text}
      source={{ document: null, id: "comment-1", issue: "CORE-1", kind: "comment" }}
      tabStops
      tree={displayTree(text)}
    />
  );
  const asked = publishedNames(new Map(), { asked: [CITING, CITING_GONE] });
  const drawn = renderRowText(page(asked));
  const words = () => drawn.view.container.querySelector(".dispatch-markdown")?.textContent;
  try {
    drawn.rerender(page(asked, row));
    await waitFor(() =>
      expect(words()).toBe(`Shapes ${PRESET_NAMES.spec} and ${PRESET_NAMES.spec}.`)
    );
    const answered = publishedNames(new Map([[CITING, "R1. Every node is whole"]]), {
      gone: new Set([CITING_GONE]),
    });
    drawn.rerender(page(answered, row));
    await waitFor(() => expect(words()).toBe(`Shapes R1. Every node is whole and ${CITING_GONE}.`));
  } finally {
    drawn.unmount();
  }
});

test("a row draws an issue's key while it reads the issue itself, and the address if there is none", async () => {
  const answer = Promise.withResolvers<never>();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockReturnValue(answer.promise);
  const text = `After ${CITING_ISSUE}.`;
  const drawn = renderRowText(<RowText markdown={text} tabStops tree={displayTree(text)} />);
  const words = () => drawn.view.container.querySelector(".dispatch-markdown")?.textContent;
  try {
    await waitFor(() => expect(getIssueSummary).toHaveBeenCalled());
    await waitFor(() => expect(words()).toBe("After CORE-9."));
    answer.reject(new ApiError(404, { code: "NOT_FOUND", error: "no such issue" }));
    await waitFor(() => expect(words()).toBe(`After ${CITING_ISSUE}.`));
  } finally {
    drawn.unmount();
    getIssueSummary.mockRestore();
  }
});

interface HeldRead {
  readonly address: string;
  readonly kind: string;
  readonly read: (asked: Promise<void>) => Mock<(...asked: never[]) => unknown>;
}

const notFound = () =>
  Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "names nothing" }));

const blockRead = (answer: () => Promise<GraphReferences>) => (asked: Promise<void>) =>
  spyOn(api, "getReferences").mockImplementation(() => asked.then(answer));

test.each<[string, HeldRead]>([
  [
    "a short id that names nothing",
    { address: CITING_SHORT, kind: PRESET_NAMES.spec, read: blockRead(notFound) },
  ],
  [
    "a short id that names two blocks",
    {
      address: CITING_SHORT,
      kind: PRESET_NAMES.spec,
      read: blockRead(() =>
        Promise.reject(new ApiError(409, { code: ID_AMBIGUOUS, error: "names 2 items" }))
      ),
    },
  ],
  [
    "a block that was emptied",
    {
      address: CITING,
      kind: PRESET_NAMES.spec,
      read: blockRead(() =>
        Promise.resolve({
          edges: [],
          node: graphNode({
            block_id: "r1",
            document: "dispatch://CORE-1/spec",
            id: "CORE-1/spec#r1",
            issue_key: "CORE-1",
            kind: "block",
            ref: CITING,
          }),
        })
      ),
    },
  ],
  [
    "a message that does not exist",
    {
      address: "dispatch://CORE-1/message/m-9",
      kind: `CORE-1 · ${NODE_REFERENCES_WORDS.kinds.message}`,
      read: (asked) => spyOn(api, "getMessage").mockImplementation(() => asked.then(notFound)),
    },
  ],
  [
    "a component that does not exist",
    {
      address: "dispatch://CORE/component/relay",
      kind: NODE_REFERENCES_WORDS.kinds.component,
      read: (asked) =>
        spyOn(api, "getArchitecture").mockImplementation(() =>
          asked.then(() => architectureTree())
        ),
    },
  ],
  [
    "a person who does not exist",
    {
      address: "dispatch://person/bob@example.com",
      kind: NODE_REFERENCES_WORDS.kinds.person,
      read: (asked) => spyOn(api, "listUsers").mockImplementation(() => asked.then(() => [])),
    },
  ],
  [
    "a role while Legion's record of the issue cannot be read",
    {
      address: "dispatch://role/releaser",
      kind: NODE_REFERENCES_WORDS.kinds.role,
      read: (asked) =>
        spyOn(api, "getIssueCollaborators").mockImplementation((key) =>
          asked.then(() => ({
            agents: [],
            issue_key: key,
            legion_registry: "unavailable",
            people: [],
          }))
        ),
    },
  ],
  [
    "an agent that does not exist",
    {
      address: "dispatch://agent/01a1bb84-93b2-74d6-9d65-fb75e08653ce",
      kind: NODE_REFERENCES_WORDS.kinds.session,
      read: (asked) =>
        spyOn(api, "getKnownSessions").mockImplementation(() =>
          asked.then(() => ({ sessions: [] }))
        ),
    },
  ],
])(
  "a row that reads %s itself draws its kind, then the address",
  async (_name, { address, kind, read }) => {
    const asked = Promise.withResolvers<void>();
    const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
    const held = read(asked.promise);
    const text = `Shapes ${address}.`;
    const drawn = renderRowText(
      <RowText
        markdown={text}
        source={{ document: null, id: "comment-1", issue: "CORE-1", kind: "comment" }}
        tabStops
        tree={displayTree(text)}
      />
    );
    const words = () => drawn.view.container.querySelector(".dispatch-markdown")?.textContent;
    try {
      await waitFor(() => expect(held).toHaveBeenCalled());
      await waitFor(() => expect(words()).toBe(`Shapes ${kind}.`));
      asked.resolve();
      await waitFor(() => expect(words()).toBe(`Shapes ${address}.`));
    } finally {
      drawn.unmount();
      held.mockRestore();
      agents.mockRestore();
    }
  }
);

test("a large row refreshed with a new equal-content tree stays complete without pending slices", async () => {
  const paragraphs = Array.from({ length: 520 }, (_, index) => `Paragraph ${index + 1}.`);
  const markdown = paragraphs.join("\n\n");
  const tree = displayTree(markdown);
  expect(tree, "the engine refused the large row's words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={markdown} tabStops tree={tree} />);
  let restoreTasks: (() => void) | undefined;
  try {
    await waitFor(() => {
      expect(
        [...drawn.view.container.querySelectorAll(".dispatch-markdown p")].map(
          (paragraph) => paragraph.textContent
        )
      ).toEqual(paragraphs);
      expect(drawn.view.container.querySelector(".dispatch-markdown")).not.toHaveAttribute(
        "data-markdown-pending"
      );
    });

    const clock = stepPageTasks();
    restoreTasks = clock.restore;
    act(() => {
      drawn.rerender(<RowText markdown={markdown} tabStops tree={tree && { ...tree }} />);
    });
    expect(
      [...drawn.view.container.querySelectorAll(".dispatch-markdown p")].map(
        (paragraph) => paragraph.textContent
      )
    ).toEqual(paragraphs);
    expect(drawn.view.container.querySelector(".dispatch-markdown")).not.toHaveAttribute(
      "data-markdown-pending"
    );
    expect(clock.pending(), "an equal-content refresh scheduled sliced continuation tasks").toBe(0);
  } finally {
    drawn.unmount();
    restoreTasks?.();
  }
});
