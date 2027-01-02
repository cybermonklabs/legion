/** @stack real On a phone, a person cuts a whole written Spec and pastes it into an empty line of
 *  the conversation. The paste becomes rows: a heading holds what stands under it, and a question,
 *  a requirement and its check are rows of their kind. Each row is stored once in its place. One
 *  Undo takes all of them back, and a page that is loaded again in the middle stores the rest. */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { documentEditor } from "./editor";
import { expect, type Page, test } from "./test";

const SPEC = `# Photo log

The log keeps each photo.

## Needs

:::requirement{#r1}
The log keeps its order.
:::

- Oldest first
  - by the time it was taken

:::ask{#q1 urgency="med" multiple="false" state="open"}
Which photo comes first?

- Oldest: It was taken first.
- Newest
:::

## Checks

:::check{#k1 serves="dispatch://ROWS-1/spec#b-r1" negative_control="Write two out of order."}
Read the log back.
:::
`;

const ROWS = [
  "comment Photo log",
  "  comment The log keeps each photo.",
  "  comment Needs",
  "    requirement The log keeps its order.",
  "      check Read the log back.",
  "    comment Oldest first",
  "      comment by the time it was taken",
  "    ask Which photo comes first?",
  "  comment Checks",
];

test.use({
  conversation: "rule",
  hasTouch: true,
  isMobile: true,
  viewport: { height: 844, width: 390 },
});

interface StoredRow {
  readonly id: string;
  readonly kind: string;
  readonly parent?: { readonly id: string; readonly kind: string } | null;
  readonly state: string;
  readonly text?: string;
}

async function storedRows(key: string): Promise<readonly string[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const { nodes } = (await response.json()) as { readonly nodes: readonly StoredRow[] };
  const ids = new Set(nodes.map(({ id }) => id));
  const under = (parent: string | undefined, depth: number): readonly string[] =>
    nodes
      .filter((node) => {
        const above = node.parent?.id;
        return above !== undefined && ids.has(above) ? above === parent : parent === undefined;
      })
      .filter(({ state }) => state !== "deleted" && state !== "retracted")
      .flatMap((node) => [
        `${"  ".repeat(depth)}${node.kind} ${node.text ?? ""}`,
        ...under(node.id, depth + 1),
      ]);
  return under(undefined, 0);
}

async function pasteIntoANewLine(page: Page): Promise<void> {
  await page.getByRole("button", { name: "Write a new line" }).tap();
  await expect(page.getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.press("ControlOrMeta+v");
}

// SLOW(>=2s): one issue, two page loads, and a Spec of nine rows that is pasted twice.
test("paste-rows: a whole Spec that is cut and pasted into the conversation becomes rows in their places, one Undo takes them back, and a reload in the middle stores each once", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "ROWS", name: "Specs that become rows" });
  const { key } = await createIssue({ project: "ROWS", spec: SPEC, title: "Move the Spec" });
  expect(key).toBe("ROWS-1");
  await page.goto(`/issues/${key}`);
  await documentEditor(page).getByText("The log keeps each photo.").tap();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("ControlOrMeta+x");
  await expect(documentEditor(page)).not.toContainText("The log keeps each photo.");
  await page
    .getByRole("tablist", { name: "Issue detail" })
    .getByRole("tab", { exact: true, name: "Conversation" })
    .tap();

  await pasteIntoANewLine(page);
  const tree = page.getByRole("tree");
  for (const row of ROWS) {
    await expect(tree.getByText(row.trim().replace(/^\w+ /, ""))).toBeVisible();
  }
  await expect(tree.getByText(":::")).toHaveCount(0);
  await expect.poll(() => storedRows(key), "each row is stored in its place").toEqual(ROWS);

  await page.keyboard.press("ControlOrMeta+z");
  await expect.poll(() => storedRows(key), "one Undo takes back every row").toEqual([]);

  let sent = 0;
  await page.route(
    (url) => url.pathname.startsWith(`/api/v2/issues/${key}/`),
    async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      sent += 1;
      return sent > 3 ? route.abort() : route.fallback();
    }
  );
  await pasteIntoANewLine(page);
  await expect.poll(() => sent, "the fourth row gets no answer").toBeGreaterThan(3);
  await page.unrouteAll();
  await page.reload();
  await expect
    .poll(() => storedRows(key), { message: "the rest is stored, each once", timeout: 20_000 })
    .toEqual(ROWS);
  await expect(page.locator("[data-tree-line]")).toHaveCount(0);
});
