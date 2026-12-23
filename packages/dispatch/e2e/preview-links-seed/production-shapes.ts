import { parseReferencesAnswer } from "../referenced-by-reading";
import { SHAPES_ANSWER } from "../referenced-by-source-shapes";

/** The shapes' answer with every key of their one project named as a production project's:
 *  `PRODA`, and `ACME/doc-2`'s project, a project document's, `PRODB`. */
export const PRODUCTION = parseReferencesAnswer(
  JSON.parse(
    JSON.stringify(SHAPES_ANSWER)
      .replaceAll('"project":"ACME"', '"project":"PRODA"')
      .replaceAll("ACME/doc-2", "PRODB/doc-2")
      .replaceAll("ACME", "PRODA")
  )
).map((edge) =>
  edge.node.id.startsWith("PRODB/doc-2")
    ? { ...edge, node: { ...edge.node, project: "PRODB" } }
    : edge
);

/** The production issue those links point at. */
export const ISSUE = "PRODA-481";
