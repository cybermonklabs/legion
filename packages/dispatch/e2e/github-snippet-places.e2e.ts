/** @stack real a pinned GitHub line link drawn as its snippet in every place a Markdown body's
 *  blocks reach: each block-body mount of a reading surface of `DISPATCH_READING_SURFACES`, with
 *  its alternate hosts, and the five Proof editor mounts, through the one route map the table
 *  rows use (`visitBlockPlaces`, e2e/markdown-table-places.ts), against the real snippet route and
 *  the fake GitHub. Every other mount keeps its source-backed reason there, mount by mount. A link
 *  left plain and a snippet not drawn are read once the page has handled every snippet answer
 *  (`snippetAnswersHandled`). */
import { randomBytes } from "node:crypto";
import type { Locator, Page, Route } from "@playwright/test";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";

import { createProject, putProjectDefaultRepository } from "./api";
import { editorDocument, installEditorHandles } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  goFile,
  linesOf,
  snippetAnswersHandled,
  watchSnippetAnswers,
} from "./github-snippet-sources";
import {
  type BlockPlaceGroup,
  type PlaceMount,
  ROW_TEXT_PLACES,
  SPEC_PLACE,
  visitBlockPlaces,
} from "./markdown-table-places";
import { expect, test } from "./test";

const REPO = "acme/p";
const PATH = "a.go";

function linksAt(pinned: string) {
  return {
    inSentence: `https://github.com/${REPO}/blob/${pinned}/${PATH}#L1-L2`,
    standalone: `https://github.com/${REPO}/blob/${pinned}/${PATH}#L10-L12`,
  };
}

const CITING_CALLOUT = fixture("callout-holding-two-paragraphs").markdown;

function filled(markdown: string, placeholder: string, text: string): string {
  if (markdown.split(placeholder).length !== 2) {
    throw new Error(`the citing callout holds ${placeholder} other than once: ${markdown}`);
  }
  return markdown.replace(placeholder, () => text);
}

function placeMarkdown(pinned: string) {
  const links = linksAt(pinned);
  return (citation?: string) => {
    const sentence = `See ${links.inSentence} in ${citation ?? "the parser"}.`;
    if (citation === undefined) return [links.standalone, sentence].join("\n\n");
    return filled(
      filled(CITING_CALLOUT, "STANDALONE-LINK", links.standalone),
      "CITING-SENTENCE",
      sentence
    );
  };
}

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

function figureFor(scope: Locator, href: string): Locator {
  return scope
    .locator("figure[data-github-snippet]")
    .filter({ has: scope.page().locator(`figcaption a[href="${href}"]`) });
}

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
  await snippetAnswersHandled(scope.page());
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
  asks: "Inbox ask cards and a document footer's ask thread",
  conversation: "Activity, Conversation, and Pinned turns and handoffs",
  documents: "decision, review, margin, backlink, and component prose",
  inbox: "the Inbox reading pane and Answers posts",
  "issue-page": "the new issue page's rows, turns and handoffs",
};

test.beforeEach(async ({ context }) => {
  await watchSnippetAnswers(context);
});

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
        },
        {
          everyMount: true,
          preparePage: (outline) => watchSnippetAnswers(outline.context()),
        }
      );
      expect(visited[0], "the spec, visited first").toBe(SPEC_PLACE);
      expect(visited.length, `places of ${group} beside the spec`).toBeGreaterThan(1);
    });
  }
});

test.describe("a pinned snippet draws in an ask text Dashboard's renderer draws as a block", () => {
  for (const place of ROW_TEXT_PLACES) {
    // SLOW(>=2s): opens the spec, then seeds an ask and opens it on the Dashboard or in Threads.
    test(place, async ({ browser, page }, testInfo) => {
      const pinned = await seedPlaces();
      const visited: string[] = [];
      await visitBlockPlaces(
        browser,
        page,
        testInfo.project.name,
        "inbox",
        placeMarkdown(pinned),
        async (name, scope, mount) => {
          visited.push(name);
          await checkPlace(name, scope, mount, pinned);
        },
        {
          preparePage: (outline) => watchSnippetAnswers(outline.context()),
          rowText: place,
        }
      );
      expect(visited).toEqual([SPEC_PLACE, place]);
    });
  }
});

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

// SLOW(>=2s): opens the live spec, an older version, the Inbox pane, a priority and the editor box.
test("the five Proof editor mounts draw pinned snippets", async ({ browser, page }, testInfo) => {
  const pinned = await seedPlaces();
  const links = linksAt(pinned);
  const gate = snippetGate();
  await installEditorHandles(page);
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
      await expect
        .poll(() => gate.waiting(), `${place}: the snippet read the mount sent`)
        .toBeGreaterThan(0);
      await expect(
        figureFor(scope, links.standalone),
        `${place}: the snippet before its answer`
      ).toHaveCount(0);
      const documentBefore = await editorDocument(scope);
      expect(
        documentBefore.markdown,
        `${place}: the editor's document holds the link as written; model text length ${documentBefore.markdown.length}, selection ${JSON.stringify(documentBefore.selection)}`
      ).toContain(links.standalone);
      expect(
        documentBefore.markdown,
        `${place}: the editor's document holds no source line`
      ).not.toContain(linesOf(10, 12).join("\n"));
      const storedBefore = await stored();
      expect(storedBefore, `${place}: the stored source holds the link`).toContain(
        links.standalone
      );
      await gate.open();
      await checkPlace(place, scope, mount, pinned);
      expect(
        (await editorDocument(scope)).markdown,
        `${place}: the editor's document after the snippet drew`
      ).toEqual(documentBefore.markdown);
      expect(await stored(), `${place}: the stored source after the snippet drew`).toBe(
        storedBefore
      );
      gate.shut();
    },
    {
      preparePage: async (outline) => {
        await installEditorHandles(outline);
        await gate.attach(outline);
        await watchSnippetAnswers(outline.context());
      },
    }
  );
  expect(visited).toEqual([
    SPEC_PLACE,
    "older spec version",
    "Inbox reading-pane document",
    "priority description",
    "new issue page's editor box",
  ]);
});
