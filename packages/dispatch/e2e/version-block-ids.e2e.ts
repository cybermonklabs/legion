import {
  createIssue,
  createNamedVersion,
  createProject,
  editArtifact,
  getArtifactVersion,
  getArtifactVersionBlocks,
} from "./api";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** The reads here are the dashboard's: a version carries its tree only for a caller that sends
 *  `Dispatch-Trees: 1`, which is the header the version view's own read sends. */
const asTheViewReadsIt = { headers: { "Dispatch-Trees": "1" }, login: "alice" } as const;

/** A node of a version's `markdown_tree` as the server wrote it: its type, the attributes it
 *  carries and its children. */
interface VersionTreeNode {
  type: string;
  attrs?: Record<string, unknown>;
  content?: VersionTreeNode[];
}

/** The node types of a display tree that are no block and carry no block id (pmdoc's
 *  `isInlineNodeType`). */
const INLINE_TYPES: Record<string, true> = {
  hardbreak: true,
  footnote_reference: true,
  html: true,
  image: true,
  text: true,
};

/** Whether `value` is a node of a version's tree: the boundary check on the answer's root, after
 *  which the tree is read under the shape above. */
function isTreeNode(value: unknown): value is VersionTreeNode {
  if (value === null || typeof value !== "object" || !("type" in value)) {
    return false;
  }
  return typeof value.type === "string";
}

/** The block id a node carries, and "" for a node carrying none. */
function blockIDOf(node: VersionTreeNode): string {
  const id = node.attrs?.blockId;
  return typeof id === "string" ? id : "";
}

/** One block the server named: where it stands in the tree, what it is and the id the answer
 *  gives it. */
interface ServerBlock {
  path: string;
  type: string;
  id: string;
}

/** Every block of `tree` in document order - every node but the document itself and the inline
 *  types - each with its path from the root and the id the server gave it. The editor draws the
 *  same blocks as nested elements in the same order, so the two lists compare one to one. */
function serverBlocks(tree: VersionTreeNode): ServerBlock[] {
  const blocks: ServerBlock[] = [];
  const walk = (node: VersionTreeNode, path: string, root: boolean): void => {
    if (!root && INLINE_TYPES[node.type] !== true) {
      blocks.push({ id: blockIDOf(node), path, type: node.type });
    }
    (node.content ?? []).forEach((child, index) => {
      walk(child, path === "" ? String(index) : `${path}.${index}`, false);
    });
  };
  walk(tree, "", true);
  return blocks;
}

/** The blocks of one version as one of the route's two answers gives them: without `blocks=true`,
 *  the version's own stored text read for display, and with it the rendering the listed blocks'
 *  byte ranges index. Both carry a tree, and every block of either holds an id. */
async function blocksOfVersion(
  artifactID: string,
  version: number,
  withBlocks: boolean
): Promise<ServerBlock[]> {
  const answer = withBlocks
    ? await getArtifactVersionBlocks(artifactID, version, asTheViewReadsIt)
    : await getArtifactVersion(artifactID, version, asTheViewReadsIt);
  if (answer === null || typeof answer !== "object" || !("markdown_tree" in answer)) {
    throw new Error(`version ${version} answered no markdown_tree`);
  }
  const tree = answer.markdown_tree;
  if (!isTreeNode(tree)) {
    throw new Error(`version ${version} answered a markdown_tree that is no node: ${String(tree)}`);
  }
  const blocks = serverBlocks(tree);
  expect(blocks.length, `version ${version} carries blocks`).toBeGreaterThan(0);
  for (const block of blocks) {
    expect(block.id, `the ${block.type} at ${block.path} of version ${version}`).not.toBe("");
  }
  return blocks;
}

/** Opens the version in the version view and answers the `data-block-id` of every block the
 *  editor drew, in the order it drew them. The marker is a sentence that version alone holds, so
 *  the ids are read once the view has the version's own text in it. */
async function drawnBlockIDs(
  page: Page,
  issueKey: string,
  version: number,
  marker: string
): Promise<string[]> {
  await page.goto(`/issues/${issueKey}/artifacts/spec?v=${version}`);
  const drawn = page.getByTestId("version-view").locator('article[aria-label="Document"]');
  await expect(drawn).toContainText(marker);
  return drawn
    .locator("[data-block-id]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-block-id") ?? ""));
}

const FIRST_VERSION = "# Release notes\n\nThe first paragraph.\n\n- One\n- Two\n\nClosing words.\n";

// SLOW(>=2s): three versions of one document, each opened four times in a page of its own.
// @pr: A past version draws with the ids the server gave its blocks, at every draw and for both answers of the version route.
test("a past version is drawn with the server's block ids, the same at each draw @pr", async ({
  browser,
}) => {
  await createProject({ key: "VBID", name: "Version block ids" });
  const issue = await createIssue({
    project: "VBID",
    spec: FIRST_VERSION,
    title: "The ids of a past version",
  });
  const artifactID = issue.primary_artifact_id;
  // Three versions: the first as the issue was created, then one that rewords the opening
  // paragraph and one that rewords the closing one. Each is named, so its number is the answer's
  // own and no settlement decides it.
  const versions: { number: number; marker: string }[] = [
    { marker: "The first paragraph.", number: 1 },
  ];
  for (const edit of [
    { find: "The first paragraph.", with: "The first paragraph, reworded." },
    { find: "Closing words.", with: "Closing words, reworded." },
  ]) {
    await editArtifact(artifactID, { ops: [{ op: "replace", ...edit }] }, { login: "alice" });
    const named = await createNamedVersion(artifactID, `after ${edit.find}`, { login: "alice" });
    versions.push({ marker: edit.with, number: named.number });
  }

  const alice = await asUser(browser, "alice");
  try {
    for (const version of versions) {
      // The answer the view reads today, which carries no blocks: two draws, each in a page of
      // its own, so each is a new view, a new editor and a new Y.Doc.
      const served = await blocksOfVersion(artifactID, version.number, false);
      for (const draw of [1, 2]) {
        const page = await alice.newPage();
        try {
          expect(
            await drawnBlockIDs(page, issue.key, version.number, version.marker),
            `draw ${draw} of version ${version.number}`
          ).toEqual(served.map((block) => block.id));
        } finally {
          await page.close();
        }
      }

      // The route's other answer, whose tree is read from the version's rendering: the view is
      // made to read it by adding blocks=true to the request it sends.
      const withBlocks = await blocksOfVersion(artifactID, version.number, true);
      for (const draw of [1, 2]) {
        const page = await alice.newPage();
        try {
          await page.route(/\/api\/v1\/artifacts\/[^/]+\/versions\/\d+(?:\?|$)/, async (route) => {
            const url = new URL(route.request().url());
            url.searchParams.set("blocks", "true");
            await route.continue({ url: url.toString() });
          });
          expect(
            await drawnBlockIDs(page, issue.key, version.number, version.marker),
            `draw ${draw} of version ${version.number} with blocks=true`
          ).toEqual(withBlocks.map((block) => block.id));
        } finally {
          await page.close();
        }
      }
    }
  } finally {
    await alice.close();
  }
});
