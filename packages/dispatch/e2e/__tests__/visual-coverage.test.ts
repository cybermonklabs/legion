/** Unit tests for the visual review's coverage (C1), independence (C2), granularity (C3), and
 *  order helpers (`e2e/visual-coverage.ts`) over plain node fixtures (no DOM library).
 *
 *  Job: the check neither Playwright nor `bun test` can do alone. Playwright runs visual rows
 *  inside its container against the real seeded corpus and cannot inject synthetic `aria-hidden`
 *  sections, boxless `display: contents` wrappers, dark-only sections, unshot error forms inside a
 *  covered root, or coupled neighbour resizes on demand, while `bun test` cannot open Chromium to
 *  run real visual shots. Because `e2e/visual-coverage.ts` exports its pure helpers from the same
 *  self-contained `coverageRuntime` function that `page.evaluate` executes in Chromium, these
 *  plain-node rows prove the exact in-page walk, granularity unwrap, order, absence, and resize
 *  logic on every pull request in `dispatch-ui-harness`. */
import { describe, expect, test } from "bun:test";
import type { Locator, Page } from "@playwright/test";

import {
  type CoverageBox,
  type CoverageNode,
  type CoverageStyle,
  type CoverageTextNode,
  checkSectionGranularity,
  findForbiddenSections,
  findPresentUnshotParts,
  findResizedNeighbours,
  findUncovered,
  isRenderedVisible,
  outOfOrder,
  type SectionSize,
  topLevelParts,
} from "../visual-coverage";
import { coveredIn, type ShotSection, unshotParts } from "../visual-sections";

const DEFAULT_BOX: CoverageBox = { height: 100, width: 300, x: 0, y: 0 };

const DEFAULT_STYLE: CoverageStyle = {
  backgroundColor: "rgba(0, 0, 0, 0)",
  backgroundImage: "none",
  borderBottomColor: "rgba(0, 0, 0, 0)",
  borderBottomStyle: "none",
  borderBottomWidth: "0px",
  borderLeftColor: "rgba(0, 0, 0, 0)",
  borderLeftStyle: "none",
  borderLeftWidth: "0px",
  borderRightColor: "rgba(0, 0, 0, 0)",
  borderRightStyle: "none",
  borderRightWidth: "0px",
  borderTopColor: "rgba(0, 0, 0, 0)",
  borderTopStyle: "none",
  borderTopWidth: "0px",
  clip: "auto",
  clipPath: "none",
  display: "block",
  opacity: "1",
  visibility: "visible",
};

function style(overrides: Partial<CoverageStyle> = {}): CoverageStyle {
  return { ...DEFAULT_STYLE, ...overrides };
}

function textNode(text: string): CoverageTextNode {
  return { nodeType: 3, textContent: text };
}

function el(
  tag: string,
  attrs: Readonly<Record<string, string>> = {},
  children: readonly (CoverageNode | CoverageTextNode | string)[] = []
): CoverageNode {
  const childNodes: (CoverageNode | CoverageTextNode)[] = children.map((child) =>
    typeof child === "string" ? textNode(child) : child
  );
  const childElements: CoverageNode[] = childNodes.filter(
    (child): child is CoverageNode => child.nodeType !== 3
  );
  const textContent = childNodes.map((child) => child.textContent ?? "").join("");
  return {
    childNodes,
    children: childElements,
    getAttribute: (name) => (Object.hasOwn(attrs, name) ? (attrs[name] ?? null) : null),
    nodeType: 1,
    tagName: tag.toUpperCase(),
    textContent,
  };
}

/** Minimal plain-node Playwright `Page` adapter implementing only the locator methods used by
 *  `unshotParts` (`getByRole`, `getByText`, `Locator.or`, `Locator.count`) so C1-absent-error
 *  exercises the real inventory locator from `e2e/visual-sections.ts` with no DOM library. */
function plainNodePage(root: CoverageNode): Page {
  const allNodes = (node: CoverageNode): CoverageNode[] => {
    const out: CoverageNode[] = [node];
    for (let i = 0; i < node.children.length; i++) {
      const child = node.children[i];
      if (child !== undefined) out.push(...allNodes(child));
    }
    return out;
  };

  const matchers = new WeakMap<Locator, () => CoverageNode[]>();
  const makeLocator = (match: () => CoverageNode[]): Locator => {
    const locator = {
      count: async () => match().length,
      or: (other: Locator) =>
        makeLocator(() => {
          const left = match();
          if (left.length > 0) return left;
          const right = matchers.get(other);
          return right === undefined ? [] : right();
        }),
    } as unknown as Locator;
    matchers.set(locator, match);
    return locator;
  };

  const nodes = allNodes(root);

  return {
    getByRole: (role: string, options?: { exact?: boolean; name?: string | RegExp }) =>
      makeLocator(() =>
        nodes.filter((node) => {
          const explicit = node.getAttribute("role");
          const implicit =
            node.tagName === "SECTION" && node.getAttribute("aria-label") !== null ? "region" : "";
          if ((explicit ?? implicit) !== role) return false;
          if (options?.name === undefined) return true;
          const label = node.getAttribute("aria-label") ?? (node.textContent ?? "").trim();
          if (options.name instanceof RegExp) return options.name.test(label);
          return options.exact ? label === options.name : label.includes(options.name);
        })
      ),
    getByText: (text: string | RegExp) =>
      makeLocator(() =>
        nodes.filter((node) => {
          const own = (node.textContent ?? "").trim();
          if (node.children.length > 0) return false;
          return text instanceof RegExp ? text.test(own) : own.includes(text);
        })
      ),
  } as unknown as Page;
}

describe("visual review coverage, independence and granularity helpers", () => {
  // C1-aria-hidden
  test("reports an unlisted visibly painted aria-hidden section", () => {
    const icon = el("svg");
    const hiddenFromAt = el(
      "section",
      { "aria-hidden": "true", "aria-label": "Decorative chart" },
      [icon]
    );
    const body = el("body", {}, [hiddenFromAt]);

    const boxOf = (node: CoverageNode): CoverageBox =>
      node === icon ? { height: 24, width: 24 } : DEFAULT_BOX;
    const styleOf = (): CoverageStyle => style();

    const uncovered = findUncovered(body, new Set(), boxOf, styleOf);
    expect(uncovered).toEqual(['region "Decorative chart"']);
  });

  // C1-sr-only
  test("ignores a visually clipped sr-only span", () => {
    const srOnly = el("span", { class: "sr-only" }, ["Skip to content"]);
    const body = el("body", {}, [srOnly]);

    const boxOf = (node: CoverageNode): CoverageBox =>
      node === srOnly ? { height: 1, width: 1 } : DEFAULT_BOX;
    const styleOf = (node: CoverageNode): CoverageStyle =>
      node === srOnly
        ? style({
            clip: "rect(0px, 0px, 0px, 0px)",
            clipPath: "inset(50%)",
          })
        : style();

    expect(findUncovered(body, new Set(), boxOf, styleOf)).toEqual([]);
  });

  // C1-frame
  test("treats an ancestor of covered sections as frame without hiding an unlisted sibling", () => {
    const coveredSection = el("section", { "aria-label": "Projects" }, ["Projects"]);
    const unlistedSibling = el("section", { "aria-label": "Stray panel" }, ["Stray"]);
    const wrapper = el("div", { "data-testid": "app-shell" }, [
      "Loose frame text",
      coveredSection,
      unlistedSibling,
    ]);
    const body = el("body", {}, [wrapper]);

    const boxOf = (): CoverageBox => DEFAULT_BOX;
    const styleOf = (node: CoverageNode): CoverageStyle =>
      node === wrapper
        ? style({
            backgroundColor: "rgb(248, 250, 252)",
            borderBottomColor: "rgb(226, 232, 240)",
            borderBottomStyle: "solid",
            borderBottomWidth: "1px",
          })
        : style({ backgroundColor: "rgb(255, 255, 255)" });

    const uncovered = findUncovered(body, new Set([coveredSection]), boxOf, styleOf);
    expect(uncovered).toEqual([
      '[data-testid="app-shell"] text "Loose frame text"',
      'region "Stray panel"',
    ]);
    expect(uncovered).not.toContain('[data-testid="app-shell"]');
  });

  // C1-main-sibling
  test("reports a painted sibling beside a route-owned root", () => {
    const routeRoot = el("section", { "aria-label": "Inbox" }, ["Inbox body"]);
    const straySibling = el("section", { "aria-label": "Unlisted banner" }, ["Banner"]);
    const main = el("main", {}, [routeRoot, straySibling]);
    const shell = el("div", { "data-testid": "app-shell" }, [main]);
    const body = el("body", {}, [shell]);

    const boxOf = (): CoverageBox => DEFAULT_BOX;
    const styleOf = (): CoverageStyle => style({ backgroundColor: "rgb(255, 255, 255)" });

    const uncovered = findUncovered(body, new Set([routeRoot]), boxOf, styleOf);
    expect(uncovered).toEqual(['region "Unlisted banner"']);

    const forbidden = findForbiddenSections(body, main, [
      { el: main, id: "page" },
      { el: routeRoot, id: "inbox-root" },
      { el: shell, id: "shell" },
      { el: body, id: "root" },
    ]);
    expect(forbidden).toEqual([
      "page: resolves to <main>",
      'shell: resolves to [data-testid="app-shell"]',
      "root: resolves to <body>",
    ]);
  });

  // C1-absent-error
  test("fails when an unshot part's error form draws inside a covered root", async () => {
    const errorLine = el("p", {}, ["Couldn't load credential requests."]);
    const inboxRoot = el("section", { "aria-label": "Inbox" }, [errorLine]);
    const main = el("main", {}, [inboxRoot]);
    const body = el("body", {}, [main]);

    // The covered root hides the error line from the coverage walk itself.
    expect(
      findUncovered(
        body,
        new Set([inboxRoot]),
        () => DEFAULT_BOX,
        () => style()
      )
    ).toEqual([]);

    const inboxUnshot = unshotParts.inbox ?? [];
    expect(inboxUnshot.length).toBeGreaterThan(0);
    const present = await findPresentUnshotParts(plainNodePage(body), inboxUnshot);
    expect(present.map((part) => part.id)).toEqual(["credential-requests"]);
  });

  // C1-contents-wrapper
  test("reports a painted fixed child of a boxless wrapper", () => {
    const reviewPanel = el("aside", { "aria-label": "Review panel" }, ["Review notes"]);
    const contentsWrapper = el("div", {}, [reviewPanel]);
    const body = el("body", {}, [contentsWrapper]);

    const boxOf = (node: CoverageNode): CoverageBox =>
      node === contentsWrapper ? { height: 0, width: 0 } : DEFAULT_BOX;
    const styleOf = (node: CoverageNode): CoverageStyle =>
      node === contentsWrapper
        ? style({ display: "contents" })
        : style({ backgroundColor: "rgb(255, 255, 255)" });

    const uncovered = findUncovered(body, new Set(), boxOf, styleOf);
    expect(uncovered).toEqual(['complementary "Review panel"']);
  });

  // C3-two-parts
  test("reports a section that holds two parts", () => {
    const nav = el("nav", { "aria-label": "Open decisions" }, ["1 open"]);
    const article = el("article", { "aria-label": "Document" }, ["Body"]);
    const section = el("section", { "aria-label": "Document editor" }, [nav, article]);

    const parts = topLevelParts(section, () => true);
    expect(parts).toEqual(['navigation "Open decisions"', 'article "Document"']);

    const failure = checkSectionGranularity({ id: "document-editor" }, parts);
    expect(failure).not.toBeNull();
    expect(failure).toContain("document-editor");
    expect(failure).toContain('navigation "Open decisions"');
    expect(failure).toContain('article "Document"');
  });

  // C3-nested
  test("counts a part inside a part once", () => {
    const list = el("ul", {}, [el("li", {}, ["Row"])]);
    const inner = el("section", { "aria-label": "Inner" }, [list]);
    const listedSection = el("div", {}, [inner]);

    const parts = topLevelParts(listedSection, () => true);
    expect(parts).toEqual(['region "Inner"']);
    expect(checkSectionGranularity({ id: "single" }, parts)).toBeNull();
  });
  // C3-list
  test("counts a list of records as one part", () => {
    const listOfArticles = el("section", { "aria-label": "Records" }, [
      el("ul", { "aria-label": "Items" }, [
        el("li", {}, [el("article", { "aria-label": "First" }, ["A"])]),
        el("li", {}, [el("article", { "aria-label": "Second" }, ["B"])]),
      ]),
    ]);

    const listParts = topLevelParts(listOfArticles, () => true);
    expect(listParts).toEqual(['list "Items"']);
    expect(checkSectionGranularity({ id: "records" }, listParts)).toBeNull();

    const tableOfForms = el("section", { "aria-label": "Projects" }, [
      el("table", { "aria-label": "Projects" }, [
        el("tbody", {}, [
          el("tr", {}, [el("td", {}, [el("form", {}, [el("button", {}, ["Save"])])])]),
          el("tr", {}, [el("td", {}, [el("form", {}, [el("button", {}, ["Save"])])])]),
        ]),
      ]),
    ]);

    const tableParts = topLevelParts(tableOfForms, () => true);
    expect(tableParts).toEqual(['table "Projects"']);
    expect(checkSectionGranularity({ id: "projects" }, tableParts)).toBeNull();
  });

  // C3-wrapped
  test("reports two parts under one wrapper", () => {
    const nav = el("nav", { "aria-label": "Open decisions" }, ["1 open"]);
    const article = el("article", { "aria-label": "Document" }, ["Body"]);
    const wrapper = el("section", { "aria-label": "Wrapper" }, [nav, article]);
    const listedSection = el("div", {}, [wrapper]);

    const parts = topLevelParts(listedSection, () => true);
    expect(parts).toEqual(['navigation "Open decisions"', 'article "Document"']);

    const failure = checkSectionGranularity({ id: "wrapped-section" }, parts);
    expect(failure).not.toBeNull();
    expect(failure).toContain("wrapped-section");
    expect(failure).toContain('navigation "Open decisions"');
    expect(failure).toContain('article "Document"');
  });

  // C3-hidden
  test("ignores a part that is not visible", () => {
    const nav = el("nav", { "aria-label": "Open decisions" }, ["1 open"]);
    const hiddenArticle = el("article", { "aria-label": "Document", hidden: "" }, ["Body"]);
    const listedSection = el("div", {}, [nav, hiddenArticle]);

    const parts = topLevelParts(listedSection, (node) => node.getAttribute("hidden") === null);
    expect(parts).toEqual(['navigation "Open decisions"']);
    expect(checkSectionGranularity({ id: "one-visible" }, parts)).toBeNull();
  });

  // C3-whole
  test("accepts a section with its reason", () => {
    const nav = el("nav", { "aria-label": "Open decisions" }, ["1 open"]);
    const article = el("article", { "aria-label": "Document" }, ["Body"]);
    const listedSection = el("div", {}, [nav, article]);

    const parts = topLevelParts(listedSection, () => true);
    expect(parts).toEqual(['navigation "Open decisions"', 'article "Document"']);
    expect(
      checkSectionGranularity(
        { id: "coupled", whole: "Both parts share the remaining viewport height." },
        parts
      )
    ).toBeNull();
  });

  // C1-order
  test("names a section listed out of the page's order", () => {
    expect(outOfOrder(["a", "b", "c"], [0, 200, 100])).toEqual(["c"]);
    expect(outOfOrder(["a", "b", "c"], [0, 100, 200])).toEqual([]);
  });

  // C1-dark-only
  test("reports a part drawn only in the dark scheme", () => {
    const covered = el("section", { "aria-label": "Main" }, ["Main"]);
    const darkOnly = el("section", { "aria-label": "Dark notice" }, ["Dark mode detail"]);
    const body = el("body", {}, [covered, darkOnly]);

    const boxOf = (node: CoverageNode): CoverageBox =>
      node === darkOnly ? { height: 60, width: 240 } : DEFAULT_BOX;
    const lightStyleOf = (node: CoverageNode): CoverageStyle =>
      node === darkOnly
        ? style({ display: "none" })
        : style({ backgroundColor: "rgb(255, 255, 255)" });
    const darkStyleOf = (node: CoverageNode): CoverageStyle =>
      node === darkOnly
        ? style({ backgroundColor: "rgb(15, 23, 42)", display: "block" })
        : style({ backgroundColor: "rgb(15, 23, 42)" });

    expect(findUncovered(body, new Set([covered]), boxOf, lightStyleOf)).toEqual([]);
    expect(findUncovered(body, new Set([covered]), boxOf, darkStyleOf)).toEqual([
      'region "Dark notice"',
    ]);
  });

  // C3-dark-only
  test("reports a second part drawn only in the dark scheme inside a listed section", () => {
    const nav = el("nav", { "aria-label": "Open decisions" }, ["1 open"]);
    const darkArticle = el("article", { "aria-label": "Dark preview" }, ["Dark only"]);
    const listedSection = el("div", {}, [nav, darkArticle]);

    const boxOf: (node: CoverageNode) => CoverageBox = () => DEFAULT_BOX;
    const lightStyleOf = (node: CoverageNode): CoverageStyle =>
      node === darkArticle ? style({ display: "none" }) : style();
    const darkStyleOf = (node: CoverageNode): CoverageStyle =>
      node === darkArticle
        ? style({ backgroundColor: "rgb(15, 23, 42)", display: "block" })
        : style();

    const lightParts = topLevelParts(listedSection, (node) =>
      isRenderedVisible(boxOf(node), lightStyleOf(node))
    );
    expect(lightParts).toEqual(['navigation "Open decisions"']);
    expect(checkSectionGranularity({ id: "panel" }, lightParts)).toBeNull();

    const darkParts = topLevelParts(listedSection, (node) =>
      isRenderedVisible(boxOf(node), darkStyleOf(node))
    );
    expect(darkParts).toEqual(['navigation "Open decisions"', 'article "Dark preview"']);
    const failure = checkSectionGranularity({ id: "panel" }, darkParts);
    expect(failure).not.toBeNull();
    expect(failure).toContain("panel");
    expect(failure).toContain('navigation "Open decisions"');
    expect(failure).toContain('article "Dark preview"');
  });

  // C2-dark-only
  test("fails when resizing a dark-only section changes a neighbour's box in dark", async () => {
    const sections: readonly ShotSection[] = [
      {
        id: "shared",
        locate: (page) => page.getByTestId("shared"),
        owner: "settings",
      },
      {
        id: "dark-banner",
        locate: (page) => page.getByTestId("dark-banner"),
        owner: "settings",
        schemes: ["dark"],
      },
    ];

    const probedInLight: string[] = [];
    const lightCovered = coveredIn(sections, "visual", "light");
    expect(lightCovered.map((s) => s.id)).toEqual(["shared"]);
    const lightResized = await findResizedNeighbours(lightCovered, (id) => {
      probedInLight.push(id);
      return {
        after: { shared: { height: 200, width: 600 } },
        before: { shared: { height: 200, width: 600 } },
        during: { shared: { height: 200, width: 600 } },
      };
    });
    expect(probedInLight).toEqual([]);
    expect(lightResized).toEqual([]);

    const darkCovered = coveredIn(sections, "visual", "dark");
    expect(darkCovered.map((s) => s.id)).toEqual(["shared", "dark-banner"]);
    const probedInDark: string[] = [];
    const baseSizes: Record<string, SectionSize> = {
      "dark-banner": { height: 80, width: 600 },
      shared: { height: 400, width: 600 },
    };
    const darkResized = await findResizedNeighbours(darkCovered, (id, axis) => {
      probedInDark.push(`${id}:${axis}`);
      const during: Record<string, SectionSize> =
        id === "dark-banner" && axis === "margin-bottom"
          ? {
              "dark-banner": { height: 80, width: 600 },
              shared: { height: 360, width: 600 },
            }
          : baseSizes;
      return { after: baseSizes, before: baseSizes, during };
    });
    expect(probedInDark).toContain("dark-banner:margin-bottom");
    expect(darkResized).toEqual([
      {
        axis: "margin-bottom",
        before: { height: 400, width: 600 },
        grown: "dark-banner",
        measured: { height: 360, width: 600 },
        neighbour: "shared",
        phase: "during",
      },
    ]);
  });

  // C1-not-found-sibling
  test("reports an unlisted sibling added beside the not-found message", () => {
    const rail = el("aside", { "aria-label": "Navigation" }, ["Inbox"]);
    const notFoundSection = el("section", {}, [el("h1", {}, ["Page not found"])]);
    const straySibling = el("section", { "aria-label": "Extra notice" }, ["Unexpected"]);
    const main = el("main", {}, [notFoundSection, straySibling]);
    const body = el("body", {}, [rail, main]);

    const boxOf = (): CoverageBox => DEFAULT_BOX;
    const styleOf = (): CoverageStyle => style({ backgroundColor: "rgb(255, 255, 255)" });

    const uncovered = findUncovered(body, new Set([rail, notFoundSection]), boxOf, styleOf);
    expect(uncovered).toEqual(['region "Extra notice"']);
  });
});
