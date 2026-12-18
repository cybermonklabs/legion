import { beforeAll, expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { Window as HappyDOMWindow } from "happy-dom";
import { type ReactNode, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { MemoryRouter, useLocation } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { createQueryClient } from "../../__tests__/proof-document";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import type { DisplayTree } from "../../api/types";
import { TextAskBlockCard } from "../doc/AskBlockCard";
import type { AskBlockHost } from "../doc/typed-block-drawing";
import { KeepNewIssuePage } from "../issue-page/new-page-parameter";
import { MarkdownBody } from "./MarkdownBody";
import { TextAskCard } from "./markdown-cards";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";
import { type PaintMarkdown, useRenderedMarkdown } from "./useRenderedMarkdown";
import { useTextReferences } from "./useTextReferences";

beforeAll(warmMarkdownRenderer);

const paint: PaintMarkdown = (element, doc, serializer) => {
  element.replaceChildren(serializer.serializeFragment(doc.content));
};

function decision(id: string, question = "Which option?"): string {
  return `:::ask{#${id}}\n${question}\n\n- First\n- Second\n:::\n`;
}

function DocumentCard({ host }: { host: AskBlockHost }): ReactNode {
  const [picked, setPicked] = useState(false);
  return (
    <>
      {createPortal(<strong>Document decision</strong>, host.header)}
      {createPortal(
        <>
          <button onClick={() => setPicked(!picked)} type="button">
            {picked ? "First chosen" : "Choose first"}
          </button>
          <MarkdownBody
            markdown={decision("quoted", "A quoted decision?")}
            surface="answers-answer"
            taskComments={WHOLE_TEXT}
          />
        </>,
        host.footer
      )}
    </>
  );
}

function Painted({
  markdown,
  tree,
  documentAsks,
}: {
  markdown: string;
  tree?: DisplayTree;
  documentAsks?: boolean;
}): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const references = useTextReferences(markdown);
  const { portals } = useRenderedMarkdown(root, markdown, tree, paint, {
    documentAsks: documentAsks ? { Card: DocumentCard } : undefined,
    references,
    taskComments: WHOLE_TEXT,
  });
  return <div ref={root}>{portals}</div>;
}

function decisions(markdown: string, documentAsks = true): ReactNode {
  return (
    <MemoryRouter>
      <TextAskCard.Provider value={TextAskBlockCard}>
        <Painted documentAsks={documentAsks} markdown={markdown} tree={displayTree(markdown)} />
      </TextAskCard.Provider>
    </MemoryRouter>
  );
}

function shell(container: HTMLElement, blockId: string): HTMLElement {
  const found = container.querySelector<HTMLElement>(`[data-dispatch-ask-block="${blockId}"]`);
  if (found === null) throw new Error(`No decision shell for ${blockId}`);
  return found;
}

test("K1: a decision keeps its slots and the choice in them after a change of position and text", async () => {
  const view = render(decisions(decision("kept")));
  const previous = shell(view.container, "kept");
  const header = previous.querySelector(":scope > [data-dispatch-ask-header]");
  const footer = previous.querySelector(":scope > [data-dispatch-ask-footer]");
  await userEvent.setup().click(within(previous).getByRole("button", { name: "Choose first" }));
  view.rerender(decisions(`${decision("new")}\n${decision("kept", "Same decision, new words?")}`));
  const current = shell(view.container, "kept");
  expect(current).not.toBe(previous);
  expect(header?.parentElement).toBe(current);
  expect(footer?.parentElement).toBe(current);
  expect(within(current).getByText("Same decision, new words?")).toBeInTheDocument();
  expect(within(current).getByRole("button", { name: "First chosen" })).toBeInTheDocument();
});

test("K2: a new decision gets new slots and a removed id does not keep its old slots", () => {
  const view = render(decisions(decision("prior")));
  const footer = shell(view.container, "prior").querySelector(
    ":scope > [data-dispatch-ask-footer]"
  );
  view.rerender(decisions(decision("new")));
  const next = shell(view.container, "new");
  expect(next.querySelector(":scope > [data-dispatch-ask-footer]")).not.toBe(footer);
  expect(within(next).getByRole("button", { name: "Choose first" })).toBeInTheDocument();
  view.rerender(decisions(decision("prior")));
  expect(
    shell(view.container, "prior").querySelector(":scope > [data-dispatch-ask-footer]")
  ).not.toBe(footer);
});

test("K3: a body without documentAsks uses the app's card and replaces its slots", () => {
  const view = render(decisions(decision("same"), false));
  const previous = view.container.querySelector("[data-dispatch-ask-footer]");
  expect(previous?.querySelector("[data-dispatch-ask-text-only]")).toBeInTheDocument();
  view.rerender(decisions(decision("same", "Edited question?"), false));
  expect(view.container.querySelector("[data-dispatch-ask-footer]")).not.toBe(previous);
  expect(view.container.querySelector("[data-dispatch-ask-text-only]")).toBeInTheDocument();
  expect(view.container.querySelector("[data-dispatch-ask-block]")).toBeNull();
});

test("K4: only the document's own decisions get the document card and block stamp", () => {
  const view = render(decisions(`${decision("one")}\n${decision("two")}`));
  for (const id of ["one", "two"]) {
    const outer = shell(view.container, id);
    expect(within(outer).getByText("Document decision")).toBeInTheDocument();
    const nested = outer.querySelector<HTMLElement>('section[data-block-id="quoted"]');
    if (nested === null) throw new Error("No decision in the footer's Markdown body");
    expect(nested).not.toHaveAttribute("data-dispatch-ask-block");
    expect(nested.querySelector("[data-dispatch-ask-text-only]")).toBeInTheDocument();
    expect(nested.querySelector("button, input, textarea, select")).toBeNull();
  }
  expect(view.container.querySelectorAll("[data-dispatch-ask-block]")).toHaveLength(2);
});

function Location() {
  const { pathname } = useLocation();
  return <output aria-label="Current location">{pathname}</output>;
}

function renderReferences(markdown: string, content: unknown[]) {
  const client = createQueryClient();
  client.setQueryData(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1/conversation?issue_page=new"]}>
      <KeepNewIssuePage>
        <QueryClientProvider client={client}>
          <Painted markdown={markdown} tree={{ type: "doc", content }} />
          <Location />
        </QueryClientProvider>
      </KeepNewIssuePage>
    </MemoryRouter>
  );
}

const comment = { attrs: { id: "thread-comment" }, type: "proofComment" };

async function followCore(link: HTMLElement): Promise<void> {
  expect(link).toHaveAttribute("href", "/issues/CORE-1");
  await userEvent.setup().click(link);
  expect(screen.getByLabelText("Current location")).toHaveTextContent(/^\/issues\/CORE-1$/);
}

test("K5: a marked reference label keeps its words, while an unmarked address is drawn by name", async () => {
  const page = (window as unknown as HappyDOMWindow).happyDOM;
  const previous = window.location.href;
  page.setURL("https://dispatch.test/issues/CORE-1/conversation?issue_page=new");
  try {
    const linkMark = { attrs: { href: "dispatch://CORE-1" }, type: "link" };
    const view = renderReferences(
      "[the route](dispatch://CORE-1)\n\n[dispatch://CORE-1](dispatch://CORE-1)",
      [
        {
          content: [
            { marks: [linkMark], text: "the ", type: "text" },
            { marks: [linkMark, comment], text: "route", type: "text" },
          ],
          type: "paragraph",
        },
        {
          content: [{ marks: [linkMark], text: "dispatch://CORE-1", type: "text" }],
          type: "paragraph",
        },
      ]
    );
    const [marked, unmarked] = within(view.container).getAllByRole("link");
    expect(marked.textContent?.trim()).toBe("the route");
    expect(marked.querySelector('[data-id="thread-comment"]')?.textContent).toBe("route");
    expect(marked.firstElementChild?.textContent?.trim()).toBe("");
    expect(unmarked.textContent?.trim()).toBe("CORE-1");
    await followCore(marked);
  } finally {
    page.setURL(previous);
  }
});

test("K6: a bare key split by an anchor mark is one link, with the mark over only its own letters", async () => {
  const page = (window as unknown as HappyDOMWindow).happyDOM;
  const previous = window.location.href;
  page.setURL("https://dispatch.test/issues/CORE-1/conversation?issue_page=new");
  try {
    const view = renderReferences("CORE-1\n\nCORE-1", [
      {
        content: [
          { text: "CO", type: "text" },
          { marks: [comment], text: "RE", type: "text" },
          { text: "-1", type: "text" },
        ],
        type: "paragraph",
      },
      { content: [{ text: "CORE-1", type: "text" }], type: "paragraph" },
    ]);
    const [split, plain] = within(view.container).getAllByRole("link");
    expect(split.textContent?.trim()).toBe("CORE-1");
    expect(split.querySelector('[data-id="thread-comment"]')?.textContent).toBe("RE");
    expect(plain.textContent?.trim()).toBe("CORE-1");
    expect(plain.querySelector("[data-id]")).toBeNull();
    await followCore(split);
  } finally {
    page.setURL(previous);
  }
});
