/** @stack real past versions read through the version routes and drawn with the server's block ids */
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

const asTheViewReadsIt = { headers: { "Dispatch-Trees": "1" }, login: "alice" } as const;

interface VersionTreeNode {
  type: string;
  attrs?: Record<string, unknown>;
  content?: VersionTreeNode[];
}

const INLINE_TYPES: Record<string, true> = {
  hardbreak: true,
  footnote_reference: true,
  html: true,
  image: true,
  text: true,
};

function isTreeNode(value: unknown): value is VersionTreeNode {
  if (value === null || typeof value !== "object" || !("type" in value)) {
    return false;
  }
  return typeof value.type === "string";
}

function blockIDOf(node: VersionTreeNode): string {
  const id = node.attrs?.blockId;
  return typeof id === "string" ? id : "";
}

interface ServerBlock {
  path: string;
  type: string;
  id: string;
}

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
test("a past version is drawn with the server's block ids, the same at each draw", async ({
  browser,
}) => {
  await createProject({ key: "VBID", name: "Version block ids" });
  const issue = await createIssue({
    project: "VBID",
    spec: FIRST_VERSION,
    title: "The ids of a past version",
  });
  const artifactID = issue.primary_artifact_id;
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

      const withBlocks = await blocksOfVersion(artifactID, version.number, true);
      for (const draw of [1, 2]) {
        const page = await alice.newPage();
        let asked = 0;
        try {
          await page.route(
            (url) =>
              url.pathname === `/api/v2/artifacts/${artifactID}` && url.searchParams.has("version"),
            async (route) => {
              asked += 1;
              const url = new URL(route.request().url());
              url.searchParams.append("include", "blocks");
              await route.continue({ url: url.toString() });
            }
          );
          expect(
            await drawnBlockIDs(page, issue.key, version.number, version.marker),
            `draw ${draw} of version ${version.number} with its blocks`
          ).toEqual(withBlocks.map((block) => block.id));
          expect(asked, "the page read the version with its blocks").toBeGreaterThan(0);
        } finally {
          await page.close();
        }
      }
    }
  } finally {
    await alice.close();
  }
});
