/** @stack real the margin sits on the live document room */
import {
  createArtifactComment,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  listArtifactComments,
  listComments,
} from "./api";
import { connectedDot, expectMark, markSpan, openedThreadCard, setSheet } from "./editor";
import { setCreatedAt } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-margin", origin: { tmux: "dispatch:1.4" } },
  as: "agent" as const,
};
const initialMarkdown = "The quick brown fox";

test("the margin lists replies written in the same second in the order they were written", async ({
  browser,
}) => {
  await createProject({ key: "ORDER", name: "Reply order" });
  const issue = await createIssue({
    project: "ORDER",
    spec: initialMarkdown,
    title: "Reply order",
  });
  const root = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, body: "root of the thread" },
    session
  );
  if (root.anchor === null) {
    throw new Error("The thread root has no anchor.");
  }
  const second = await createComment(
    issue.key,
    { body: "written second", reply_to: root.id },
    session
  );
  const first = await createComment(
    issue.key,
    { body: "written first", reply_to: root.id },
    session
  );
  await setCreatedAt("comments", first.id, "2026-10-02T00:00:01.12Z");
  await setCreatedAt("comments", second.id, "2026-10-02T00:00:01.123456Z");
  const stamped = new Map(
    (await listComments(issue.key)).map((item) => [item.id, item.created_at])
  );
  expect([stamped.get(first.id), stamped.get(second.id)]).toEqual([
    "2026-10-02T00:00:01.12Z",
    "2026-10-02T00:00:01.123456Z",
  ]);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    await expectMark(page, root.anchor.mark_id, "brown");
    await markSpan(page, root.anchor.mark_id).click();
    const card = openedThreadCard(page, "chromium", root.id);
    await expect(card.getByRole("list", { name: "Replies" }).getByRole("listitem")).toHaveText([
      /written first/,
      /written second/,
    ]);
  } finally {
    await alice.close();
  }
});

test("the margin lists unplaced threads written in the same second newest first", async ({
  browser,
}) => {
  await createProject({ key: "UNPL", name: "Unplaced order" });
  const document = await createProjectDocument("UNPL", {
    content: "The astrolabe handbook is a project document.",
    name: "handbook.md",
  });
  const newer = await createArtifactComment(document.artifact.id, { body: "root written second" });
  const older = await createArtifactComment(document.artifact.id, { body: "root written first" });
  await setCreatedAt("comments", older.id, "2026-10-02T00:00:01.12Z");
  await setCreatedAt("comments", newer.id, "2026-10-02T00:00:01.123456Z");
  const stamped = new Map(
    (await listArtifactComments(document.artifact.id)).map((item) => [item.id, item])
  );
  expect(
    [older.id, newer.id].map((id) => [stamped.get(id)?.anchor, stamped.get(id)?.created_at])
  ).toEqual([
    [null, "2026-10-02T00:00:01.12Z"],
    [null, "2026-10-02T00:00:01.123456Z"],
  ]);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/projects/UNPL/documents/${document.artifact.slug}`);
    await expect(connectedDot(page)).toHaveText("connected");
    await setSheet(page, "chromium", true);
    const cards = page.getByTestId("margin-sheet").locator('[data-testid^="margin-comment-"]');
    await expect(cards).toHaveText([/root written second/, /root written first/]);
    const [upper, lower] = await Promise.all([
      cards.nth(0).boundingBox(),
      cards.nth(1).boundingBox(),
    ]);
    expect(upper?.y ?? Number.POSITIVE_INFINITY).toBeLessThan(lower?.y ?? Number.NEGATIVE_INFINITY);
  } finally {
    await alice.close();
  }
});
