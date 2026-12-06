import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import * as ts from "typescript";

import {
  AGENT_ARTIFACT_PATH,
  AGENT_LIVE_PATH,
  AGENT_WORKSPACE_PATH,
  ANSWERS_PATH,
  PERSON_PATH,
} from "../../web/src/features/refs/page-routes";
import { walkRoutes } from "../two-builds-routes";

// The two-builds walk (e2e/two-builds.multiprocess.e2e.ts) asks the other build's process for
// exactly the chunks the routes it visits load, so a page app.tsx adds without a row in
// e2e/two-builds-routes.ts is a page whose chunk a rolling release can fail to serve unseen.
const appPath = fileURLToPath(new URL("../../web/src/app.tsx", import.meta.url));
const app = readFileSync(appPath, "utf8");

/** The path constants app.tsx's router names instead of a literal. */
const pathConstants: Record<string, string> = {
  AGENT_ARTIFACT_PATH,
  AGENT_LIVE_PATH,
  AGENT_WORKSPACE_PATH,
  ANSWERS_PATH,
  PERSON_PATH,
};

const lazyPages = [...app.matchAll(/^const (\w+) = lazy\(/gm)].map((match) => match[1]);

/** The value of `opening`'s attribute `name`, or undefined where it has none. */
function attributeValue(
  opening: ts.JsxOpeningLikeElement,
  name: string,
  source: ts.SourceFile
): ts.JsxAttributeValue | undefined {
  for (const property of opening.attributes.properties) {
    if (ts.isJsxAttribute(property) && property.name.getText(source) === name) {
      return property.initializer;
    }
  }
  return undefined;
}

/** One `<Route>` element of app.tsx: its `path`, a literal or a path constant, and the component
 *  its `element` renders (`Navigate` for a redirect). */
function routeOf(
  opening: ts.JsxOpeningLikeElement,
  source: ts.SourceFile
): { page: string; path: string } {
  const line = source.getLineAndCharacterOfPosition(opening.getStart(source)).line + 1;
  const pathValue = attributeValue(opening, "path", source);
  const path =
    pathValue !== undefined && ts.isStringLiteral(pathValue)
      ? pathValue.text
      : pathValue !== undefined &&
          ts.isJsxExpression(pathValue) &&
          pathValue.expression !== undefined &&
          ts.isIdentifier(pathValue.expression)
        ? pathConstants[pathValue.expression.text]
        : undefined;
  if (path === undefined) {
    throw new Error(`app.tsx's <Route> at line ${line} names a path this test does not resolve`);
  }
  const elementValue = attributeValue(opening, "element", source);
  let rendered =
    elementValue !== undefined && ts.isJsxExpression(elementValue)
      ? elementValue.expression
      : undefined;
  while (rendered !== undefined && ts.isParenthesizedExpression(rendered)) {
    rendered = rendered.expression;
  }
  const page =
    rendered !== undefined && ts.isJsxSelfClosingElement(rendered)
      ? rendered.tagName.getText(source)
      : rendered !== undefined && ts.isJsxElement(rendered)
        ? rendered.openingElement.tagName.getText(source)
        : undefined;
  if (page === undefined) {
    throw new Error(`app.tsx's <Route> at line ${line} renders no element this test reads`);
  }
  return { page, path };
}

/** Every `<Route>` element of app.tsx, read from its syntax tree rather than its lines, so a route
 *  the formatter writes over several lines - as it writes one whose `element` is long - is read
 *  as well as a one-line one. */
function routerRoutesOf(text: string): { page: string; path: string }[] {
  const source = ts.createSourceFile(
    appPath,
    text,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TSX
  );
  const routes: { page: string; path: string }[] = [];
  const visit = (node: ts.Node): void => {
    const opening = ts.isJsxElement(node)
      ? node.openingElement
      : ts.isJsxSelfClosingElement(node)
        ? node
        : undefined;
    if (opening !== undefined && opening.tagName.getText(source) === "Route") {
      routes.push(routeOf(opening, source));
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return routes;
}

const routerRoutes = routerRoutesOf(app);

const walked = (route: { page?: string; path: string }) => `${route.page} at ${route.path}`;

describe("the two-builds walk's route list", () => {
  test("app.tsx declares lazy pages and routes this test can read", () => {
    expect(lazyPages.length).toBeGreaterThan(0);
    expect(routerRoutes.length).toBeGreaterThan(0);
  });

  test("covers every page app.tsx loads with lazy()", () => {
    const walkedPages = new Set<string>(walkRoutes.map((route) => route.page));
    expect(lazyPages.filter((page) => page !== undefined && !walkedPages.has(page))).toEqual([]);
  });

  test("is exactly app.tsx's router: every route, each with the page it renders", () => {
    expect(walkRoutes.map(walked).sort()).toEqual(routerRoutes.map(walked).sort());
  });
});
