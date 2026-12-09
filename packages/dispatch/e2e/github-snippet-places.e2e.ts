/** @stack real a pinned GitHub line link drawn as its snippet in every place a Markdown body's
 *  blocks reach: each reading surface of `DISPATCH_READING_SURFACES` that paints block bodies, with
 *  its alternate mounts, and the five Proof editor mounts, through the one route map the table
 *  rows use (`visitBlockPlaces`, e2e/markdown-table-places.ts), against the real snippet route and
 *  the fake GitHub. The surfaces that paint inline or preview text alone keep their source-backed
 *  reasons there, so a new surface with neither a route nor a reason fails the visit. */
import { randomBytes } from "node:crypto";
import type { Locator, Page, Route } from "@playwright/test";

import { createProject, putProjectDefaultRepository } from "./api";
import type { Clipboard } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { goFile, linesOf } from "./github-snippet-sources";
import {
  type BlockPlaceGroup,
  type PlaceMount,
  SPEC_PLACE,
  visitBlockPlaces,
} from "./markdown-table-places";
import { expect, test } from "./test";

/** A short repository and path, so the body with a citation fits the server's 240-character item
 *  excerpt (the `referenced-by-excerpt` place). */
const REPO = "acme/p";
const PATH = "a.go";

/** The standalone link each place draws as its snippet, and the link inside a sentence it must
 *  leave a link. */
function linksAt(pinned: string) {
  return {
    inSentence: `https://github.com/${REPO}/blob/${pinned}/${PATH}#L1-L2`,
    standalone: `https://github.com/${REPO}/blob/${pinned}/${PATH}#L10-L12`,
  };
}

/** The body every place holds: the standalone link alone in its paragraph, then a sentence with
 *  the other link inside it, naming the citation when the place needs one. */
function placeMarkdown(pinned: string) {
  const links = linksAt(pinned);
  return (citation?: string) =>
    [links.standalone, `See ${links.inSentence} in ${citation ?? "the parser"}.`].join("\n\n");
}

/** Seeds the fake GitHub's PUBLIC repository holding PATH at a commit of its own, and a project
 *  Alice sees whose default repository it is; answers the commit. */
async function seedPlaces(): Promise<string> {
  const pinned = randomBytes(20).toString("hex");
  await seedFakeGithub({
    [REPO]: {
      commits: [pinned],
      contents: "read",
      installation_id: 4766,
      source_files: { [PATH]: goFile(30) },
      visibility: "PUBLIC",
    },
  });
  await createProject({ key: "PLACES", name: "Places" });
  await putProjectDefaultRepository("PLACES", REPO);
  return pinned;
}

/** The snippet figure of `scope` whose header links to `href`. */
function figureFor(scope: Locator, href: string): Locator {
  return scope
    .locator("figure[data-github-snippet]")
    .filter({ has: scope.page().locator(`figcaption a[href="${href}"]`) });
}

/** Holds `place` to drawing the standalone link as its source lines under a header that links to
 *  GitHub, and the link inside a sentence as an ordinary link; in an editor, the snippet is a
 *  widget the editor does not edit, beside the paragraph it keeps as written. */
async function checkPlace(
  place: string,
  scope: Locator,
  mount: PlaceMount,
  pinned: string
): Promise<void> {
  const links = linksAt(pinned);
  const figure = figureFor(scope, links.standalone).first();
  await expect(figure, `${place}: the snippet`).toBeVisible();
  await expect(figure.locator("figcaption a"), `${place}: the header's link`).toHaveAttribute(
    "href",
    links.standalone
  );
  await expect(figure.locator('[data-snippet-part="file"]'), `${place}: the header`).toHaveText(
    `${REPO}/${PATH}`
  );
  await expect(figure.locator("pre code"), `${place}: the source lines`).toHaveText(
    linesOf(10, 12).join("\n")
  );
  await expect(
    scope.locator(`a[href="${links.inSentence}"]`).first(),
    `${place}: the in-sentence link`
  ).toBeVisible();
  await expect(
    figureFor(scope, links.inSentence),
    `${place}: a snippet of the in-sentence link`
  ).toHaveCount(0);
  if (mount === "editor") {
    expect(
      await figure.evaluate((element) => element.closest('[contenteditable="false"]') !== null),
      `${place}: the snippet is a widget the editor does not edit`
    ).toBe(true);
    await expect(scope, `${place}: the paragraph the editor keeps`).toContainText(links.standalone);
  }
}

const postGroups: Record<Exclude<BlockPlaceGroup, "editors">, string> = {
  agents: "Agents rows, live turns, and broadcasts",
  conversation: "Activity, Conversation, and the new issue page's turns and handoffs",
  documents: "decision, review, margin, backlink, and component prose",
  inbox: "Inbox and Answers posts",
};

test.describe("a pinned snippet draws in every block-body place", () => {
  for (const [group, title] of Object.entries(postGroups)) {
    // SLOW(>=2s): opens the spec, then writes fixtures and visits the group's browser routes.
    test(title, async ({ browser, page }, testInfo) => {
      const pinned = await seedPlaces();
      const visited: string[] = [];
      await visitBlockPlaces(
        browser,
        page,
        testInfo.project.name,
        group as BlockPlaceGroup,
        placeMarkdown(pinned),
        async (place, scope, mount) => {
          visited.push(place);
          await checkPlace(place, scope, mount, pinned);
        }
      );
      expect(visited[0], "the spec, visited first").toBe(SPEC_PLACE);
      expect(visited.length, `places of ${group} beside the spec`).toBeGreaterThan(1);
    });
  }
});

/** A gate over every snippet request of the pages it is attached to: while it is shut each one
 *  waits at the page, so a place opens with its links not yet drawn; `open` lets the waiting
 *  requests and every later one through, and `shut` makes the next ones wait again. */
function snippetGate() {
  let opened = false;
  let waiting: Route[] = [];
  return {
    async attach(page: Page): Promise<void> {
      await page.route(
        (url) => /^\/api\/v[12]\/repositories\/[^/]+\/[^/]+\/snippet$/.test(url.pathname),
        async (route) => {
          if (opened) await route.continue();
          else waiting.push(route);
        }
      );
    },
    waiting: () => waiting.length,
    async open(): Promise<void> {
      opened = true;
      const routes = waiting;
      waiting = [];
      await Promise.all(routes.map((route) => route.continue()));
    },
    shut(): void {
      opened = false;
    },
  };
}

/** The document of the editor `scope` holds, serialized by the editor itself: the whole document
 *  is selected and copied through the editor's own copy handler, so ProseMirror serializes its
 *  document nodes (e2e/editor.ts, `copy`) and a widget drawn beside them, which is no document
 *  node, adds nothing. */
async function editorDocument(scope: Locator): Promise<Clipboard> {
  return scope.evaluate(async (element) => {
    const root = element.matches(".ProseMirror")
      ? element
      : element.querySelector<HTMLElement>(".ProseMirror");
    if (!(root instanceof HTMLElement)) throw new Error("no editor document in the place's scope");
    root.focus({ preventScroll: true });
    const range = document.createRange();
    range.selectNodeContents(root);
    const selection = document.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    // ProseMirror reads the DOM selection on the selectionchange that follows.
    await new Promise((resolve) => setTimeout(resolve, 100));
    const data = new DataTransfer();
    root.dispatchEvent(
      new ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData: data })
    );
    selection?.removeAllRanges();
    return { html: data.getData("text/html"), text: data.getData("text/plain") };
  });
}

// SLOW(>=2s): opens the live spec, an older version, the Inbox pane, a priority and the editor box.
test("the five Proof editor mounts draw pinned snippets", async ({ browser, page }, testInfo) => {
  const pinned = await seedPlaces();
  const links = linksAt(pinned);
  const gate = snippetGate();
  await gate.attach(page);
  const visited: string[] = [];
  await visitBlockPlaces(
    browser,
    page,
    testInfo.project.name,
    "editors",
    placeMarkdown(pinned),
    async (place, scope, mount, stored) => {
      expect(mount, `${place}: an editor mount`).toBe("editor");
      if (stored === undefined) throw new Error(`${place}: an editor mount with no stored source`);
      visited.push(place);
      // The mount is open and its snippet read waits at the page: nothing is drawn yet.
      await expect
        .poll(() => gate.waiting(), `${place}: the snippet read the mount sent`)
        .toBeGreaterThan(0);
      await expect(
        figureFor(scope, links.standalone),
        `${place}: the snippet before its answer`
      ).toHaveCount(0);
      const documentBefore = await editorDocument(scope);
      expect(
        documentBefore.text,
        `${place}: the editor's document holds the link as written`
      ).toContain(links.standalone);
      expect(
        documentBefore.text,
        `${place}: the editor's document holds no source line`
      ).not.toContain(linesOf(10, 12).join("\n"));
      const storedBefore = await stored();
      expect(storedBefore, `${place}: the stored source holds the link`).toContain(
        links.standalone
      );
      await gate.open();
      await checkPlace(place, scope, mount, pinned);
      // Drawing the snippet changed neither the editor's document nor the source the server keeps.
      expect(
        await editorDocument(scope),
        `${place}: the editor's document after the snippet drew`
      ).toEqual(documentBefore);
      expect(await stored(), `${place}: the stored source after the snippet drew`).toBe(
        storedBefore
      );
      gate.shut();
    },
    { preparePage: (outline) => gate.attach(outline) }
  );
  expect(visited).toEqual([
    SPEC_PLACE,
    "older spec version",
    "Inbox reading-pane document",
    "priority description",
    "new issue page's editor box",
  ]);
});
