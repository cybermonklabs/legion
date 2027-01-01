// Count file `routes` of the census group `lists`: the e2e route lists that the contribution
// index retires. Each route's review is a `*.review.ts` file of its feature, and the index renders
// them into e2e/review.generated.ts, so e2e/review-routes.ts writes no route entry (an object with
// `name` and `pattern`). The walk of two builds reads its paths from ROUTES, so
// e2e/two-builds-routes.ts writes no path row (an object with a `path` written as a string). The
// route table itself, ROUTES of web/src/route-data.ts, is another task's list and is not counted
// here.
import ts from "typescript";
import { trackedFiles } from "../../tree-files";
import type { CensusGroup, CensusHit } from "../census";
import { lineOf, readSource } from "../lists-read";

const REVIEW_ROUTES = "packages/dispatch/e2e/review-routes.ts";
const TWO_BUILDS_ROUTES = "packages/dispatch/e2e/two-builds-routes.ts";

function propertyNames(literal: ts.ObjectLiteralExpression): Map<string, ts.ObjectLiteralElement> {
  const names = new Map<string, ts.ObjectLiteralElement>();
  for (const property of literal.properties) {
    const name = property.name;
    if (name !== undefined && (ts.isIdentifier(name) || ts.isStringLiteral(name))) {
      names.set(name.text, property);
    }
  }
  return names;
}

// The object literals of source that keep is true of.
function objectsWhere(
  source: ts.SourceFile,
  keep: (properties: Map<string, ts.ObjectLiteralElement>) => boolean
): ts.ObjectLiteralExpression[] {
  const found: ts.ObjectLiteralExpression[] = [];
  const visit = (node: ts.Node): void => {
    if (ts.isObjectLiteralExpression(node) && keep(propertyNames(node))) found.push(node);
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}

function writtenString(property: ts.ObjectLiteralElement | undefined): boolean {
  return (
    property !== undefined &&
    ts.isPropertyAssignment(property) &&
    (ts.isStringLiteral(property.initializer) ||
      ts.isNoSubstitutionTemplateLiteral(property.initializer))
  );
}

export default {
  name: "routes",
  async run(repoRoot) {
    const tracked = new Set(await trackedFiles(repoRoot, ["packages/dispatch/e2e"]));
    const hits: CensusHit[] = [];
    const counts: Record<string, number> = {};
    const reviews = readSource(repoRoot, tracked, REVIEW_ROUTES);
    const entries = objectsWhere(
      reviews,
      (properties) => properties.has("name") && properties.has("pattern")
    );
    for (const entry of entries) {
      hits.push({
        path: REVIEW_ROUTES,
        detail: `line ${lineOf(reviews, entry)} writes a route entry; a route's review is a *.review.ts file of its feature`,
      });
    }
    counts["route entries written in e2e/review-routes.ts"] = entries.length;
    const walk = readSource(repoRoot, tracked, TWO_BUILDS_ROUTES);
    const rows = objectsWhere(walk, (properties) => writtenString(properties.get("path")));
    for (const row of rows) {
      hits.push({
        path: TWO_BUILDS_ROUTES,
        detail: `line ${lineOf(walk, row)} writes a path row; the walk reads its paths from ROUTES`,
      });
    }
    counts["path rows written in e2e/two-builds-routes.ts"] = rows.length;
    return { counts, filesRead: 2, hits };
  },
} satisfies CensusGroup;
