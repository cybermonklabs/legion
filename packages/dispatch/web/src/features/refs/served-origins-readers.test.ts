import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { IssueReferenceSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor, within } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import { createElement, type ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { hereHref, setDispatchOrigins } from "../../api/origins";
import { joinSplitLinks } from "../issue-page/joined-links";
import { KeepIssueParameter } from "../issue-page/new-page-parameter";
import { RowText } from "../issue-page/RowText";
import { citedReferences as rowCitedReferences } from "../issue-page/row-references";
import { headRefs } from "./head-refs";
import { citedReferences, warmMarkdownRenderer } from "./markdown-engine";
import { THREADS_TAB } from "./page-routes";
import { collectReferenceAnchors } from "./RefLink";
import { useWholeRouteRead } from "./reference-queries";
import { nodeRouteFromHref, referenceRouteFromHref } from "./routes";
import { readTextReferences } from "./text-references";
import { Unfurl } from "./Unfurl";
import { useTextReferences } from "./useTextReferences";

const testWindow = window as unknown as HappyDOMWindow;

const CANONICAL = "https://a.example.test";
const SERVED = "https://b.example.test";
const FORMER = "https://old.example.test";
const OTHER = "https://other.example.test";

const NAMED = [CANONICAL, SERVED, FORMER];

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let pageBefore = "about:blank";

beforeEach(() => {
  pageBefore = window.location.href;
  testWindow.happyDOM.setURL(`${SERVED}/issues/CORE-2`);
  setDispatchOrigins(NAMED);
});

afterEach(() => {
  testWindow.happyDOM.setURL(pageBefore);
});

function board(origin: string): string {
  return `${origin}/projects/CORE?view=board#top`;
}

function newQueryClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function linkPass(origin: string) {
  const root = document.createElement("div");
  root.innerHTML = `<p><a href="${origin}/issues/CORE-1">${origin}/issues/CORE-1</a> <a href="${board(origin)}">board</a></p>`;
  collectReferenceAnchors(root);
  const [issue, project] = root.querySelectorAll("a");
  return {
    board: project?.getAttribute("href"),
    opens: issue?.getAttribute("href"),
    reference: issue?.getAttribute("data-dispatch-ref"),
  };
}

const coreSummary: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "testing",
  title: "Design decision",
};

async function unfurlCard(origin: string) {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(coreSummary);
  const view = render(
    createElement(
      QueryClientProvider,
      { client: newQueryClient() },
      createElement(Unfurl, { body: `${origin}/issues/CORE-1` })
    )
  );
  try {
    const cards = view.container.querySelector<HTMLElement>('section[aria-label="References"]');
    const card =
      cards === null ? null : await within(cards).findByRole("link", { name: /Design decision/ });
    return {
      asked: [...new Set(getIssueSummary.mock.calls.map(([key]) => key))],
      card: card?.getAttribute("href") ?? null,
    };
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
}

const SHORT_ID = "1a2b3c4d";
const WHOLE_ID = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d";

async function wholeRoute(origin: string) {
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({
      id: WHOLE_ID,
      kind: "comment",
      ref: `${origin}/issues/CORE-1/comments/${WHOLE_ID}`,
    }),
  });
  const queryClient = newQueryClient();
  const hook = renderHook(
    () => useWholeRouteRead({ id: SHORT_ID, key: "CORE-1", kind: "comment" }),
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client: queryClient }, children),
    }
  );
  try {
    await waitFor(() => expect(hook.result.current.resolution.isSuccess).toBe(true));
    return hook.result.current.route;
  } finally {
    hook.unmount();
    getReferences.mockRestore();
  }
}

function readInText(origin: string) {
  const { references } = readTextReferences(`See ${origin}/issues/CORE-1 here.`);
  return references.map(({ reference }) => reference);
}

function citedByTheHook(origin: string) {
  const queryClient = newQueryClient();
  const hook = renderHook(() => useTextReferences(`See ${origin}/issues/CORE-1 here.`), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
  try {
    return [...hook.result.current.cited];
  } finally {
    hook.unmount();
  }
}

function Place(): ReactNode {
  const at = useLocation();
  return createElement("output", { "data-place": "" }, `${at.pathname}${at.search}${at.hash}`);
}

async function rowClick(origin: string) {
  const text = `See [the board](${board(origin)}).`;
  const tree = displayTree(text);
  if (tree === undefined) throw new Error("the engine refused the node's words");
  setDispatchOrigins([]);
  const view = render(
    createElement(
      QueryClientProvider,
      { client: newQueryClient() },
      createElement(
        MemoryRouter,
        { initialEntries: ["/issues/CORE-1"] },
        createElement(RowText, { markdown: text, tree }),
        createElement(Place)
      )
    )
  );
  let left = false;
  const stop = (event: Event) => {
    left = !event.defaultPrevented;
    event.preventDefault();
  };
  try {
    const link = await waitFor(() => {
      const found = view.container.querySelector("a");
      expect(found?.textContent).toBe("the board");
      return found;
    });
    expect(link?.getAttribute("href")).toBe(board(origin));
    setDispatchOrigins(NAMED);
    document.addEventListener("click", stop);
    act(() => {
      link?.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    return {
      at: view.container.querySelector("[data-place]")?.textContent,
      leftToTheBrowser: left,
    };
  } finally {
    document.removeEventListener("click", stop);
    view.unmount();
  }
}

function KeepThreads({ children }: { children?: ReactNode }): ReactNode {
  return KeepIssueParameter({ ...THREADS_TAB, children });
}

function keptParameterClick(origin: string) {
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/issues/CORE-2?threads=1"] },
      createElement(
        KeepThreads,
        null,
        createElement("a", { href: `${origin}/issues/CORE-2/activity#top` }, "the activity"),
        createElement(Place)
      )
    )
  );
  let left = false;
  const stop = (event: Event) => {
    left = !event.defaultPrevented;
    event.preventDefault();
  };
  try {
    document.addEventListener("click", stop);
    act(() => {
      view.container
        .querySelector("a")
        ?.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    return {
      at: view.container.querySelector("[data-place]")?.textContent,
      leftToTheBrowser: left,
    };
  } finally {
    document.removeEventListener("click", stop);
    view.unmount();
  }
}

function joinedPieces(origin: string): string[] {
  const address = `${origin}/issues/CORE-1`;
  const body = document.createElement("div");
  body.innerHTML =
    `<p><a href="${address}">the </a><strong><a href="${address}">issue</a></strong>` +
    `<a href="${address}"> page</a></p>`;
  joinSplitLinks(body);
  return [...body.querySelectorAll("a")].map((anchor) => anchor.textContent ?? "");
}

const readers: readonly (readonly [string, (origin: string) => unknown, unknown, unknown])[] = [
  [
    "RefLink.tsx's link pass",
    linkPass,
    { board: board(SERVED), opens: "/issues/CORE-1", reference: "dispatch://CORE-1" },
    { board: board(OTHER), opens: `${OTHER}/issues/CORE-1`, reference: null },
  ],
  [
    "Unfurl.tsx's cards",
    unfurlCard,
    { asked: ["CORE-1"], card: "/issues/CORE-1" },
    { asked: [], card: null },
  ],
  [
    "reference-target.ts's useWholeRouteRead",
    wholeRoute,
    { id: WHOLE_ID, key: "CORE-1", kind: "comment" },
    undefined,
  ],
  [
    "routes.ts's referenceRouteFromHref",
    (origin: string) => referenceRouteFromHref(`${origin}/issues/CORE-1`),
    { key: "CORE-1", kind: "issue" },
    undefined,
  ],
  [
    "routes.ts's nodeRouteFromHref",
    (origin: string) => nodeRouteFromHref(`${origin}/issues/CORE-1/spec`),
    { key: "CORE-1", kind: "spec" },
    undefined,
  ],
  [
    "head-refs.ts's headRefs, which moves a cut inside a reference back to its start",
    (origin: string) => headRefs(`see ${origin}/issues/CORE-1 now`, 12, "…"),
    "see…",
    "see https:/…",
  ],
  [
    "markdown-engine.ts's citedReferences",
    (origin: string) => [...citedReferences(`See ${origin}/issues/CORE-1 here.`, undefined)],
    ["dispatch://CORE-1"],
    [],
  ],
  [
    "row-references.ts's citedReferences",
    (origin: string) => rowCitedReferences(`See ${origin}/issues/CORE-1 here.`),
    ["dispatch://CORE-1"],
    [],
  ],
  ["text-references.ts's readTextReferences", readInText, ["dispatch://CORE-1"], []],
  ["useTextReferences.ts's useTextReferences", citedByTheHook, ["dispatch://CORE-1"], []],
  [
    "origins.ts's hereHref",
    (origin: string) => hereHref(board(origin)),
    board(SERVED),
    board(OTHER),
  ],
  [
    "RowText.tsx's click in a node's words",
    rowClick,
    { at: "/projects/CORE?view=board#top", leftToTheBrowser: false },
    { at: "/issues/CORE-1", leftToTheBrowser: true },
  ],
  [
    "new-page-parameter.tsx's click on a rendered link from an address with ?threads=1",
    keptParameterClick,
    { at: "/issues/CORE-2/activity?threads=1#top", leftToTheBrowser: false },
    { at: "/issues/CORE-2?threads=1", leftToTheBrowser: true },
  ],
  [
    "joined-links.ts's joinSplitLinks, which leaves a link the reference pass reads in its pieces",
    joinedPieces,
    ["the ", "issue", " page"],
    ["the issue page"],
  ],
];

test.each(readers)(
  "%s reads a link at each address whoami names as Dispatch's, and one at another host as the link it is",
  async (_reader, read, atDispatch, elsewhere) => {
    for (const origin of NAMED) {
      expect(await read(origin), `a link at ${origin}`).toEqual(atDispatch);
    }
    expect(await read(OTHER), `a link at ${OTHER}`).toEqual(elsewhere);
  }
);

test("a row's words read before whoami names a former address are read again once it does", () => {
  const text = `See ${FORMER}/issues/CORE-1 here.`;
  setDispatchOrigins([CANONICAL, SERVED]);
  expect(rowCitedReferences(text)).toEqual([]);

  setDispatchOrigins(NAMED);

  expect(rowCitedReferences(text)).toEqual(["dispatch://CORE-1"]);
});
