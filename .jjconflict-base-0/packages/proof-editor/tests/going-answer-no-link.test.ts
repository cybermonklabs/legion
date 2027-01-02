import { test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { applyParseRemarkPlugins } from "../src/remark-plugins.js";

interface FilteredAnswer {
  probe: string;
  answer: string;
  filtered: string;
}

interface FilteredAnswers {
  answers: FilteredAnswer[];
}

interface TreeNode {
  type: string;
  url?: string;
  value?: string;
  children?: TreeNode[];
}

const LINKING: Record<string, true> = { link: true, image: true, html: true };

const answerParser = applyParseRemarkPlugins(unified().use(remarkParse), {
  rawHtml: "text",
  softBreaks: "space",
  typedBlocks: { mode: "none" },
});

const rendererManifest = JSON.parse(
  readFileSync(join(import.meta.dir, "../node_modules/remark-gfm/package.json"), "utf8")
) as { version: string };
const renderer = `remark-gfm ${rendererManifest.version}`;

const fixturePath = join(import.meta.dir, "../../envoy/going/testdata/filtered-answers.json");
const fixture = JSON.parse(readFileSync(fixturePath, "utf8")) as FilteredAnswers;

function linkingNodes(markdown: string): string[] {
  const tree = answerParser.runSync(answerParser.parse(markdown), markdown) as TreeNode;
  const found: string[] = [];
  const walk = (node: TreeNode): void => {
    if (LINKING[node.type]) found.push(`${node.type}:${node.url ?? node.value ?? ""}`);
    for (const child of node.children ?? []) walk(child);
  };
  walk(tree);
  return found;
}

for (const { probe, answer, filtered } of fixture.answers) {
  test(`a reader is given no link: ${probe}`, () => {
    const found = linkingNodes(filtered);
    if (found.length > 0) {
      throw new Error(
        `${renderer} reads ${found.join(", ")} out of the probe ${JSON.stringify(probe)}:\n` +
          `  the model wrote    ${JSON.stringify(answer)}\n` +
          `  the filter emitted ${JSON.stringify(filtered)}\n` +
          "Regenerate the golden with `go test -tags testhooks ./going " +
          "-run TestTheFilteredAnswersAreWhatTheFilterEmits -update` in packages/envoy after a " +
          "filter change."
      );
    }
  });
}
