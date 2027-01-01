/** @stack real
 *  The priority a sub-issue takes from the nearest issue above it that has one, read in a browser
 *  and by the real `dispatch` command against the real stack (dispatch://INFRA-5793, j-c-stack).
 *
 *  The server decides everything these rows read: it climbs from an issue with no priority of
 *  its own to the nearest issue above it that has one and answers `resolved_priority` and
 *  `priority_from` on every read the pages and the command make - the issue, the project's list,
 *  the Inbox, a reference's preview - and filters the list by it; and it refuses a move, a clear
 *  and a new child that would make work P0 from a credential without p0, unless the new child's
 *  writer is the session its parent's role holders name as the architect. The second row also
 *  reads back that each refused write wrote nothing.
 *
 *  The pages' own components are read by the web app's unit tests (W1 to W9 of the plan), and
 *  the command's words by `packages/envoy-client`'s; what is here is that the server's answer
 *  reaches each surface whole.
 */
import { mkdirSync } from "node:fs";

import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getIssue,
  listIssues,
  putIssueRoleHolders,
} from "./api";
import { runDispatch } from "./dispatch-cli";
import { listTrigger } from "./filters";
import { inboxRow } from "./inbox-pane";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const TITLES = {
  root: "Rotate every signing key",
  child: "Revoke the leaked deploy token",
  ownP2: "Audit who reads the vault",
  ownP2Child: "Chart the services behind the proxy",
  p1Root: "Move the build farm to new hosts",
  ownP0: "Patch the runner escape",
  ownP0Child: "Rebuild the base image without curl",
  none: "Tidy the onboarding guide",
} as const;

interface Tree {
  readonly root: string;
  readonly child: string;
  readonly ownP2: string;
  readonly ownP2Child: string;
  readonly p1Root: string;
  readonly ownP0: string;
  readonly ownP0Child: string;
  readonly none: string;
}

async function seedTree(): Promise<Tree> {
  await createProject({ key: "CORE", name: "Core" });
  const root = await createIssue({ priority: 0, project: "CORE", title: TITLES.root });
  expect(root.key, "the first issue of CORE").toBe("CORE-1");
  const child = await createIssue({ parent: root.key, project: "CORE", title: TITLES.child });
  const ownP2 = await createIssue({
    parent: root.key,
    priority: 2,
    project: "CORE",
    title: TITLES.ownP2,
  });
  const ownP2Child = await createIssue({
    parent: ownP2.key,
    project: "CORE",
    title: TITLES.ownP2Child,
  });
  const p1Root = await createIssue({ priority: 1, project: "CORE", title: TITLES.p1Root });
  const ownP0 = await createIssue({
    parent: p1Root.key,
    priority: 0,
    project: "CORE",
    title: TITLES.ownP0,
  });
  const ownP0Child = await createIssue({
    parent: ownP0.key,
    project: "CORE",
    title: TITLES.ownP0Child,
  });
  const none = await createIssue({ project: "CORE", title: TITLES.none });
  for (const issue of [child, ownP2Child, ownP0Child, none]) {
    expect(issue.priority, `${issue.key} is seeded with no priority of its own`).toBeNull();
  }
  return {
    child: child.key,
    none: none.key,
    ownP0: ownP0.key,
    ownP0Child: ownP0Child.key,
    ownP2: ownP2.key,
    ownP2Child: ownP2Child.key,
    p1Root: p1Root.key,
    root: root.key,
  };
}

const WIDE = { height: 900, width: 1440 } as const;

const BOARD = { height: 900, width: 1920 } as const;

function inherited(level: string, from: string): string {
  return `${level} · from ${from}`;
}

async function expectPageControl(
  page: Page,
  key: string,
  level: string,
  from: string
): Promise<void> {
  await page.goto(`/issues/${key}`);
  const header = page.getByTestId("issue-header");
  await expect(
    listTrigger(header, `Priority level of ${key}`),
    `the priority control of ${key}'s header`
  ).toHaveCount(1);
  await expect(header, `${key}'s priority control`).toContainText(inherited(level, from));
  await expect(
    header.getByRole("link", { exact: true, name: from }),
    `the link to ${from} beside ${key}'s priority`
  ).toHaveAttribute("href", `/issues/${from}`);
}

function tableKeys(page: Page): Promise<string[]> {
  return page
    .locator("[data-issue-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-issue-row") ?? ""));
}

// SLOW(>=2s): eight issues, three asks and a comment seeded, then three issue pages, the board,
test("a sub-issue shows the priority it inherits, and the issue it comes from, on every page", async ({
  browser,
}) => {
  const tree = await seedTree();
  const asker = {
    actor: { id: "e2e-priority-asker", kind: "session" as const },
    as: "agent" as const,
  };
  const rootAsk = await createAsk(tree.root, { question: "Which keys rotate first?" }, asker);
  const childAsk = await createAsk(tree.child, { question: "Who holds the leaked token?" }, asker);
  const noneAsk = await createAsk(tree.none, { question: "Which guide page goes first?" }, asker);
  await createComment(tree.none, { body: `The guide waits on dispatch://${tree.child}.` }, asker);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(WIDE);

    await expectPageControl(page, tree.child, "P0", tree.root);
    await expectPageControl(page, tree.ownP0Child, "P0", tree.ownP0);
    await expectPageControl(page, tree.ownP2Child, "P2", tree.ownP2);

    await page.goto("/projects/CORE/issues?sort=priority,key");
    await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
    await expect
      .poll(() => tableKeys(page), "the issues table sorted by priority, then key")
      .toEqual([
        tree.root,
        tree.child,
        tree.ownP0,
        tree.ownP0Child,
        tree.p1Root,
        tree.ownP2,
        tree.ownP2Child,
        tree.none,
      ]);
    const priorityCell = page
      .locator(`[data-issue-row="${tree.child}"]`)
      .getByRole("cell")
      .filter({ has: listTrigger(page, `Priority level of ${tree.child}`) });
    await expect(priorityCell, "the child's Priority cell").toContainText(
      inherited("P0", tree.root)
    );
    await expect(
      priorityCell.getByRole("link", { exact: true, name: tree.root }),
      "the link to the root in the child's Priority cell"
    ).toHaveAttribute("href", `/issues/${tree.root}`);
    await page.goto("/projects/CORE/issues?f.priority=0");
    await expect
      .poll(async () => (await tableKeys(page)).sort(), "the issues table's P0 filter")
      .toEqual([tree.root, tree.child, tree.ownP0, tree.ownP0Child].sort());

    await page.setViewportSize(BOARD);
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await page.getByRole("button", { name: "Show lanes" }).click();
    await expect(page.getByRole("button", { name: "Hide lanes" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    const p0Lane = page.getByRole("region", { name: "P0 lane" });
    await expect(
      p0Lane.getByRole("article", { name: `${tree.root} ${TITLES.root}` }),
      "the root's own P0 card in the P0 lane"
    ).toBeVisible();
    await expect(
      p0Lane.getByRole("article", { name: `${tree.child} ${TITLES.child}` }),
      "the child's card in the P0 lane"
    ).toContainText(inherited("P0", tree.root));

    await page.setViewportSize(WIDE);
    await page.goto("/?group=priority");
    await expect(inboxRow(page, rootAsk.id), "the ask on the root").toHaveAttribute(
      "data-inbox-group",
      "P0"
    );
    await expect(inboxRow(page, noneAsk.id), "the ask on the issue with none").toHaveAttribute(
      "data-inbox-group",
      "none"
    );
    await expect(inboxRow(page, childAsk.id), "the ask on the child").toHaveAttribute(
      "data-inbox-group",
      "P0"
    );
    await expect(page.getByRole("button", { name: "P0 (2)" })).toBeVisible();
    const tag = inboxRow(page, childAsk.id).getByTitle(`P0, from ${tree.root}`);
    await expect(tag, "the child's priority tag").toHaveText("P0");
    await expect(tag, "the child's priority tag").toHaveAccessibleName(`P0, from ${tree.root}`);

    await page.goto(`/issues/${tree.none}/conversation`);
    const reference = page
      .getByRole("list", { name: "Conversation turns" })
      .getByRole("link", { name: TITLES.child });
    await expect(reference).toBeVisible();
    await reference.hover();
    const card = page.getByRole("tooltip");
    await expect(card, "the preview card of the child").toContainText(TITLES.child);
    await expect(card, "the preview card of the child").toContainText(inherited("P0", tree.root));

    await withIssuePage(alice, "alice");
    await gotoIssue(page, `/issues/${tree.child}`);
    await openDetails(page);
    const row = page
      .getByTestId("issue-margin")
      .locator("[data-margin-section] > div > div")
      .filter({ has: page.getByText(PROPERTY_LABELS.priority, { exact: true }) });
    await expect(row, "the Priority row of the child's Details").toContainText(
      inherited("P0", tree.root)
    );
    await expect(
      row.getByRole("link", { exact: true, name: tree.root }),
      "the link to the root in the child's Priority row"
    ).toHaveAttribute("href", `/issues/${tree.root}`);
  } finally {
    await alice.close();
  }
});

function priorityLines(stdout: string): string[] {
  return stdout.split("\n").filter((line) => line.startsWith("Priority level:"));
}

const MOVES = /\bmov(?:e|es|ing)\b/i;
const CLEARS = /\bclear(?:s|ing|ed)?\b/i;
const NEEDS_P0 = /\b(?:needs?|requires?) (?:the )?p0\b/i;
const NEW_CHILD = [/\bparent\b/i, /\bP0\b|\b[Pp]riority (?:of )?0\b/, NEEDS_P0, /\barchitect\b/i];

function expectHelpSays(
  help: string,
  flags: readonly string[],
  words: readonly RegExp[],
  says: string
): void {
  const lines = help.split("\n");
  const sentences = flags
    .flatMap((flag) => {
      const start = lines.findIndex(
        (line) => line === `  ${flag}` || line.startsWith(`  ${flag} `)
      );
      const next = lines.findIndex((line, index) => index > start && /^ {2}--/.test(line));
      return start === -1 ? [] : lines.slice(start + 1, next === -1 ? undefined : next);
    })
    .map((line) => line.trim())
    .join(" ")
    .split(/[.!?](?:\s+|$)/);
  expect
    .soft(
      sentences.filter((sentence) => words.every((word) => word.test(sentence))),
      `the help under ${flags.join(" and ")} says that ${says}, among ${JSON.stringify(sentences)}`
    )
    .not.toEqual([]);
}

const ARCHITECT = "e2e-runner-architect";

const REFUSED_CHILD = "Pin the toolchain checksum";
const ARCHITECT_CHILD = "Write the escape incident timeline";

// SLOW(>=2s): eleven cold `bun` starts of the real `dispatch` command around a role holder
test("the command prints an inherited priority, and refuses a move, a clear and a new child of a P0 issue without p0", async ({
  page,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the command runs outside the browser");
  test.setTimeout(240_000);
  const tree = await seedTree();
  const home = testInfo.outputPath("dispatch-home");
  mkdirSync(home, { recursive: true });

  for (const [key, line] of [
    [tree.child, `Priority level: P0 (from ${tree.root})`],
    [tree.ownP0Child, `Priority level: P0 (from ${tree.ownP0})`],
  ] as const) {
    const read = await runDispatch(["read", "--issue", key], home);
    expect(read.code, `read --issue ${key}: ${read.stdout}${read.stderr}`).toBe(0);
    expect
      .soft(priorityLines(read.stdout), `the Priority line of read --issue ${key}`)
      .toEqual([line]);
  }

  const listed = await runDispatch(["issues", "--project", "CORE", "--priority", "0"], home);
  expect(listed.code, `issues --priority 0: ${listed.stdout}${listed.stderr}`).toBe(0);
  expect
    .soft(
      listed.stdout.split("\n").find((line) => line.startsWith(`${tree.child} `)),
      `the row of ${tree.child} that issues --project CORE --priority 0 prints: ${listed.stdout}`
    )
    .toContain(`P0 (from ${tree.root})`);

  const updateHelp = await runDispatch(["issue-update", "--help"], home);
  expect(updateHelp.code, `issue-update --help: ${updateHelp.stderr}`).toBe(0);
  expectHelpSays(updateHelp.stdout, ["--parent"], [MOVES, NEEDS_P0], "a move under it needs p0");
  expectHelpSays(
    updateHelp.stdout,
    ["--priority", "--clear-priority"],
    [CLEARS, NEEDS_P0],
    "a clear needs p0"
  );
  const createHelp = await runDispatch(["issue", "--help"], home);
  expect(createHelp.code, `issue --help: ${createHelp.stderr}`).toBe(0);
  expectHelpSays(
    createHelp.stdout,
    ["--parent", "--priority"],
    NEW_CHILD,
    "a new child of a P0 issue needs p0, but from its architect"
  );

  await putIssueRoleHolders(tree.ownP0, [{ role: "architect", session: ARCHITECT }]);
  for (const [what, argv] of [
    ["a move under the P0 root", ["issue-update", "--issue", tree.none, "--parent", tree.root]],
    ["a clear under the P0 root", ["issue-update", "--issue", tree.ownP2, "--clear-priority"]],
    [
      "a new child of the P0 middle",
      ["issue", "--project", "CORE", "--title", REFUSED_CHILD, "--parent", tree.ownP0],
    ],
  ] as const) {
    const refused = await runDispatch(argv, home);
    const printed = `${refused.stdout}${refused.stderr}`;
    expect.soft(refused.code, `${what}: ${printed}`).toBe(1);
    expect
      .soft(
        printed
          .split("\n")
          .some((line) => line.includes("OAUTH_SCOPE_REQUIRED") && /\bp0\b/.test(line)),
        `${what} prints OAUTH_SCOPE_REQUIRED and p0: ${printed}`
      )
      .toBe(true);
  }
  expect
    .soft((await getIssue(tree.none)).parent, `${tree.none}'s parent after the refused move`)
    .toBeNull();
  expect
    .soft((await getIssue(tree.ownP2)).priority, `${tree.ownP2}'s priority after the refused clear`)
    .toBe(2);
  expect
    .soft(
      (await listIssues("CORE")).map((issue) => issue.key).sort(),
      "CORE's issues after the refused new child"
    )
    .toEqual(Object.values(tree).sort());

  const filed = await runDispatch(
    ["issue", "--project", "CORE", "--title", ARCHITECT_CHILD, "--parent", tree.ownP0],
    home,
    { session: ARCHITECT }
  );
  expect(filed.code, `the architect's new child: ${filed.stdout}${filed.stderr}`).toBe(0);
  const created = /^Created (\S+):/m.exec(filed.stdout)?.[1];
  expect(created, `the key dispatch issue printed: ${filed.stdout}`).toBeDefined();
  const key = created ?? "";
  const read = await runDispatch(["read", "--issue", key], home);
  expect(read.code, `read --issue ${key}: ${read.stdout}${read.stderr}`).toBe(0);
  expect
    .soft(priorityLines(read.stdout), `the Priority line of read --issue ${key}`)
    .toEqual([`Priority level: P0 (from ${tree.ownP0})`]);

  await page.setViewportSize(WIDE);
  await expectPageControl(page, key, "P0", tree.ownP0);
});
