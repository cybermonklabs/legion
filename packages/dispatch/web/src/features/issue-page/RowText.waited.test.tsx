import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { type ReactNode, useMemo } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import type { DisplayTree } from "../../api/types";
import * as markdownEngine from "../refs/markdown-engine";
import * as plainText from "../refs/plain-text";
import { ReferenceNamesProvider, usePublishReferenceNames } from "../refs/reference-names";
import * as referenceTarget from "../refs/reference-target";
import { NoTooltips } from "./NoTooltips";
import { publishedNames } from "./projection-fixture";
import { ROW_TIMING, RowText } from "./RowText";

/**
 * A text whose read sent no reading of it waits for the shared engine, drawing nothing, and is
 * drawn once the engine has loaded. While it waits it asks no name of any reference its words
 * hold, sends no request, and mounts no read and no element: what it reads then is the hooks it
 * calls and the values they hold, which a later drawing reads again. Drawn then, it is the text
 * a reading draws at once: each pass the text makes over its own box - the controls it holds
 * taken out of the tab order, both the ones it is drawn with and the ones its words bring later,
 * its references linked, and its first line marked - reaches the words it drew after its wait,
 * as it reaches the words of a text drawn at once. The engine's load stands still through the
 * exports the text reads it by (`loadedEngine`, `warmMarkdownRenderer`, through
 * `useLoadedEngine`), as `NodeRow.drawn.test.tsx` holds it for a row, until the case lands it.
 */

beforeAll(async () => {
  await markdownEngine.warmMarkdownRenderer();
});

/** Every stand-in a case made, put back after it. */
let restores: (() => void)[] = [];
afterEach(() => {
  cleanup();
  for (const restore of restores.reverse()) restore();
  restores = [];
});

/** The engine's load, still out: `loadedEngine` answers no engine and `warmMarkdownRenderer`
 *  waits, until `land` lands the load with the engine this file loaded. */
function holdEngine(): { readonly land: () => Promise<void> } {
  const load = Promise.withResolvers<void>();
  const loaded = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockReturnValue(load.promise);
  restores.push(() => {
    loaded.mockRestore();
    warm.mockRestore();
  });
  return {
    land: () =>
      act(async () => {
        loaded.mockRestore();
        load.resolve();
      }),
  };
}

/** Every request the page sends from now on, by what it names: a fetch or an XHR by its address,
 *  and a socket's frame. Each is refused, so none reaches the test's network. */
function watchRequests(): () => string[] {
  const sent: string[] = [];
  const fetches = spyOn(globalThis, "fetch").mockImplementation(((input: RequestInfo | URL) => {
    sent.push(`fetch ${input instanceof Request ? input.url : String(input)}`);
    return Promise.reject(new Error("a waiting text sent a request"));
  }) as typeof fetch);
  const opens = spyOn(XMLHttpRequest.prototype, "open").mockImplementation(
    (_method: string, address: string | URL) => {
      sent.push(`xhr ${String(address)}`);
    }
  );
  const frames = spyOn(WebSocket.prototype, "send").mockImplementation(() => {
    sent.push("socket frame");
  });
  restores.push(() => {
    fetches.mockRestore();
    opens.mockRestore();
    frames.mockRestore();
  });
  return () => sent;
}

/** Lets the commit's effects run, and any read they start send its request. */
function settle(): Promise<void> {
  return act(async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 20);
    await promise;
  });
}

/** An agent session a text's words name: a party, whose name a row reads on its own. */
const SESSION = "7c0f3a52-5d0e-4b8e-9a51-2f4d6c8e1b90";

/** What a text asks of its own reads of its references' names from now on: each address it hands
 *  `useReferenceNamesWhereUnread`, and the route of each read it mounts. A mounted read
 *  (`plain-text.tsx`'s `OwnNameRead`) draws no element, so it is seen by the target read it makes
 *  (`useReferenceTarget`). Each call goes through to the hook. */
function watchOwnReads(): { readonly asked: () => string[]; readonly mounted: () => string[] } {
  const asked: string[] = [];
  const mounted: string[] = [];
  const unread = plainText.useReferenceNamesWhereUnread;
  const target = referenceTarget.useReferenceTarget;
  const addresses = spyOn(plainText, "useReferenceNamesWhereUnread").mockImplementation(
    (given, issue) => {
      asked.push(...given);
      return unread(given, issue);
    }
  );
  const reads = spyOn(referenceTarget, "useReferenceTarget").mockImplementation(
    (route, options) => {
      mounted.push(route === undefined ? "none" : JSON.stringify(route));
      return target(route, options);
    }
  );
  restores.push(() => {
    addresses.mockRestore();
    reads.mockRestore();
  });
  return { asked: () => asked, mounted: () => mounted };
}

/** The names the page's one batched read brought, published as the page publishes them. */
function Named({ children }: { children: ReactNode }): ReactNode {
  const names = useMemo(
    () => publishedNames(new Map([["dispatch://CORE-2", "Draw the children"]])),
    []
  );
  usePublishReferenceNames(names);
  return children;
}

/** Draws `text` as the page's slots draw a row's words, inside the line box a row lays its words
 *  and its trail out in, on the page of the issue CORE-1, with the page's names published;
 *  `redraw` draws it again in the same tree, as a read of the tree again does. */
function draw(text: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const page = (inside: ReactNode) => (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/issues/CORE-1"]}>
        <ReferenceNamesProvider>
          <Named>
            <NoTooltips>
              <div data-line="">{inside}</div>
            </NoTooltips>
          </Named>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(page(text));
  return { ...view, redraw: (inside: ReactNode) => view.rerender(page(inside)) };
}

/** A text's words in Markdown: a link out of the page, bold words, and a reference the page
 *  named. */
const WORDS = "See [the guide](https://example.com/guide) and draw **bold** words as CORE-2 says.";

/** `text` drawn after the engine's wait: drawn with no reading while the load is out, which draws
 *  nothing, and then once the load has landed. */
async function drawnAfterWait(text: ReactNode) {
  const engine = holdEngine();
  const view = draw(text);
  expect(view.container.textContent, "the text drew its words while the engine loads").toBe("");
  await engine.land();
  await waitFor(() => expect(view.container.textContent).toContain("bold"));
  return view;
}

/** The link to `address` in `container`. */
function linkTo(container: HTMLElement, address: string): HTMLElement | null {
  return container.querySelector<HTMLElement>(`a[href="${address}"]`);
}

/** What a case reads of a drawn text: the element its first line is marked on, the row's links
 *  to its references, and each control's tab index, by its address or its tag. */
function drawnFacts(container: HTMLElement) {
  return {
    marked: [...container.querySelectorAll(`[elementtiming="${ROW_TIMING}"]`)].map(
      (element) => element.localName + (element.hasAttribute("data-line") ? "[data-line]" : "")
    ),
    references: [...container.querySelectorAll("a[data-row-reference]")].map((anchor) =>
      anchor.getAttribute("data-row-reference")
    ),
    tabIndexes: [...container.querySelectorAll<HTMLElement>("a[href], button, [tabindex]")].map(
      (element) => `${element.getAttribute("href") ?? element.localName} ${element.tabIndex}`
    ),
  };
}

test("a text that waited for the engine keeps its controls out of the tab order, the ones it is drawn with and the ones its words bring later", async () => {
  const view = await drawnAfterWait(<RowText markdown={WORDS} />);
  const guide = linkTo(view.container, "https://example.com/guide");
  expect(guide, "the text drew no link to the guide").not.toBeNull();
  expect(guide?.tabIndex, "the guide's link takes a tab stop of its own in the outline").toBe(-1);
  // A later read's words bring a link of their own, which the row's pass does not make.
  view.redraw(<RowText markdown={`${WORDS} Read [the notes](https://example.com/notes) too.`} />);
  await waitFor(() => {
    const notes = linkTo(view.container, "https://example.com/notes");
    expect(notes, "the words drawn again hold no link to the notes").not.toBeNull();
    expect(notes?.tabIndex, "the notes' link takes a tab stop of its own").toBe(-1);
  });
});

test("a text that waited for the engine is drawn as a text with a reading is drawn at once", async () => {
  const reading = displayTree(WORDS) as DisplayTree;
  const atOnce = draw(
    <RowText elementTiming={ROW_TIMING} markdown={WORDS} trailFollows tree={reading} />
  );
  await waitFor(() =>
    expect(atOnce.container.querySelector("a[data-row-reference]")).not.toBeNull()
  );
  const expected = drawnFacts(atOnce.container);
  expect(expected).toEqual({
    marked: ["div[data-line]"],
    references: ["dispatch://CORE-2"],
    tabIndexes: ["https://example.com/guide -1", "/issues/CORE-2 -1"],
  });
  atOnce.unmount();
  const waited = await drawnAfterWait(
    <RowText elementTiming={ROW_TIMING} markdown={WORDS} trailFollows />
  );
  await waitFor(() => expect(drawnFacts(waited.container)).toEqual(expected));
});

test("a text that waited for the engine in a view no tree's keys reach keeps its controls in the tab order", async () => {
  const view = await drawnAfterWait(<RowText markdown={WORDS} tabStops />);
  expect(linkTo(view.container, "https://example.com/guide")?.tabIndex).toBe(0);
});

test("a text with no reading asks no name, sends no request and mounts no read while the engine loads", async () => {
  holdEngine();
  const sent = watchRequests();
  const reads = watchOwnReads();
  // CORE-2 is a name the page published. The agent session is a party, which the page's names
  // read is never asked about (`unreadOf` keeps it), so a text that read its words' references
  // would ask its own read of it, and mount that read.
  const words = `Draw the outline as CORE-2 says, and ask dispatch://agent/${SESSION} to look.`;
  const view = draw(<RowText markdown={words} />);
  await settle();
  // The three together, so a failure names each of them that a waiting text did.
  const none = { asked: [], mounted: [], sent: [] };
  const waited = () => ({ asked: reads.asked(), mounted: reads.mounted(), sent: sent() });
  expect(waited(), "the waiting text asked, sent or mounted").toEqual(none);
  const line = view.container.querySelector("[data-line]");
  expect(line?.childElementCount, "the waiting text drew an element").toBe(0);
  expect(line?.textContent).toBe("");
  // A press made while the engine loads draws the rows again: the text still waits, and still
  // asks, sends and mounts nothing.
  view.redraw(<RowText focused markdown={words} />);
  await settle();
  expect(waited(), "the waiting text drawn again asked, sent or mounted").toEqual(none);
  expect(line?.childElementCount, "the waiting text drawn again drew an element").toBe(0);
});
