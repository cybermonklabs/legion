/** @stack real a bare address reads as its target's current name, which is the server's own
 *  resolution of the reference, re-read after the write that names it */
import { statusText } from "../web/src/features/project/board-model";
import {
  boxSession,
  plannerSession,
  reviewerSession,
  setLiveSessions,
  setSessionRecord,
  setSessionStopped,
} from "./agents";
import {
  createAgentMessage,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactBlocks,
  getArtifactText,
  getIssueArtifactText,
  listComments,
  patchIssue,
  renameArtifact,
  userHeaders,
} from "./api";
import { documentEditor } from "./editor";
import { gotoIssue, openDetails } from "./issue-page";
import { showWholeHistory } from "./issue-page-m";
import { commentField, pickReference } from "./ref-picker";
import {
  expandedComment,
  issueReferenceName,
  PERSON_LOGIN,
  RENDERED_BODY,
  ROLE_TOKEN,
  referenceAgent,
  UNKNOWN_PERSON_LOGIN,
  UNKNOWN_PERSON_REFERENCE,
} from "./reference-surfaces";
import { expect, type Locator, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const WORDS = "the warm one";

// SLOW(>=2s): two page loads - the Conversation and the document - and a rename that has to
test("a bare address is named by the target's current name, a worded link reads as its author's words, and a rename moves only the first", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({ project: "CORE", title: "Reference host" });
  const target = await createIssue({ project: "CORE", title: "Warm the cache" });
  const address = `dispatch://${target.key}`;
  const body = `${address} and [${WORDS}](${address}) and [${address}](${address}) and ${UNKNOWN_PERSON_REFERENCE}.`;
  await editArtifact(
    host.primary_artifact_id,
    { ops: [{ after: "end", markdown: body, op: "insert" }] },
    referenceAgent
  );
  const comment = await createComment(host.key, { body }, referenceAgent);

  const named = (title: string) => issueReferenceName({ ...target, title });
  const worded = `${statusText(target.status)} ${WORDS}`;
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${host.key}/conversation`);
    const card = await expandedComment(page, comment.id);

    const addressed = card.getByRole("link", { exact: true, name: named(target.title) });
    await expect(addressed).toHaveCount(2);
    await expect(addressed).toHaveText([target.key, target.key]);
    await expect(card.getByRole("link", { exact: true, name: worded })).toHaveCount(1);
    await expect(card).toContainText(UNKNOWN_PERSON_LOGIN);
    await expect(card.getByRole("link", { name: UNKNOWN_PERSON_LOGIN })).toHaveCount(0);

    await patchIssue(target.key, { title: "Warm the cache first" });
    await expect(
      card.getByRole("link", { exact: true, name: named("Warm the cache first") })
    ).toHaveCount(2, { timeout: 30_000 });
    await expect(card.getByRole("link", { exact: true, name: worded })).toHaveCount(1);
    await expect(
      card.getByRole("link", { exact: true, name: named("Warm the cache") })
    ).toHaveCount(0);

    await page.goto(`/issues/${host.key}/spec`);
    const editor = documentEditor(page);
    await expect(
      editor.getByRole("link", { exact: true, name: named("Warm the cache first") })
    ).toHaveCount(2);
    await expect(editor.getByRole("link", { exact: true, name: WORDS })).toHaveCount(1);
    await expect(editor).toContainText(UNKNOWN_PERSON_LOGIN);
    await expect(editor.getByRole("link", { name: UNKNOWN_PERSON_LOGIN })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two page loads - the Conversation and the document - each waiting for the
test("an address whose target does not exist reads as its writer's words with no link, in a comment as in a document", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({ project: "CORE", title: "Reference host" });
  const target = await createIssue({ project: "CORE", title: "Warm the cache" });
  const missing = [
    "dispatch://CORE-99",
    "dispatch://CORE-99/spec",
    "dispatch://CORE-99/comment/00000000-0000-4000-8000-000000000000",
    "dispatch://NOPE-1",
  ];
  const body = `${missing.map((address, index) => `Line ${index + 1} names ${address} here.`).join("\n\n")}\n\nAnd dispatch://${target.key} is real.\n`;
  await editArtifact(
    host.primary_artifact_id,
    { ops: [{ after: "end", markdown: body, op: "insert" }] },
    referenceAgent
  );
  const comment = await createComment(host.key, { body }, referenceAgent);
  const named = issueReferenceName(target);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();

    const expectWordsWithNoLink = async (scope: Locator) => {
      await expect(scope.getByRole("link", { exact: true, name: named })).toHaveCount(1);
      for (const address of missing) {
        await expect(scope).toContainText(address);
        await expect(scope.getByRole("link", { exact: true, name: address })).toHaveCount(0);
      }
    };

    await page.goto(`/issues/${host.key}/conversation`);
    await expectWordsWithNoLink(await expandedComment(page, comment.id));

    await page.goto(`/issues/${host.key}/spec`);
    await expectWordsWithNoLink(documentEditor(page));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two page loads, each waiting for the present reference to draw its title before
test("a document its issue does not hold, a component of a project with no architecture and a session Dispatch does not know read as their words with no link", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({ project: "CORE", title: "Reference host" });
  const target = await createIssue({ project: "CORE", title: "Warm the cache" });
  const missing = [
    `dispatch://${target.key}/artifact/no-such-doc-md`,
    "dispatch://CORE/component/nope",
    "dispatch://agent/00000000-0000-4000-8000-000000000000",
  ];
  const body = `${missing.map((address, index) => `Line ${index + 1} names ${address} here.`).join("\n\n")}\n\nAnd dispatch://${target.key} is real.\n`;
  await editArtifact(
    host.primary_artifact_id,
    { ops: [{ after: "end", markdown: body, op: "insert" }] },
    referenceAgent
  );
  const comment = await createComment(host.key, { body }, referenceAgent);
  const named = issueReferenceName(target);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();

    const expectWordsWithNoLink = async (scope: Locator) => {
      await expect(scope.getByRole("link", { exact: true, name: named })).toHaveCount(1);
      for (const address of missing) {
        await expect.soft(scope).toContainText(address);
        await expect.soft(scope.getByRole("link", { exact: true, name: address })).toHaveCount(0);
      }
      await expect
        .soft(scope.getByRole("link", { exact: true, name: target.title }))
        .toHaveCount(0);
    };

    await page.goto(`/issues/${host.key}/conversation`);
    await expectWordsWithNoLink(await expandedComment(page, comment.id));

    await page.goto(`/issues/${host.key}/spec`);
    await expectWordsWithNoLink(documentEditor(page));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): mentions the relay first tries through a silent bus, then settles once it answers
test("a session whose mention is still on its way reads as its words, and becomes a link with no reload only if the listener holds that session", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const unknown = "00000000-0000-4000-8000-000000000003";
  const stopped = "00000000-0000-4000-8000-000000000004";
  await setLiveSessions([
    boxSession(unknown, "Unknown"),
    boxSession(stopped, "Stopped", { capabilities: ["steer"] }),
  ]);
  await setSessionRecord(unknown, "absent");
  await setSessionStopped(stopped, true);
  await setSessionRecord(unknown, "unreadable");
  await setSessionRecord(stopped, "unreadable");
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({ project: "CORE", title: "Reference host" });
  const addresses = [unknown, stopped].map((session) => `dispatch://agent/${session}`);
  const comment = await createComment(
    host.key,
    { body: `The first is ${addresses[0]} and the second is ${addresses[1]} here.` },
    referenceAgent
  );
  const mentionStates = async () =>
    (await listComments(host.key))
      .flatMap((row) => row.deliveries ?? [])
      .map((delivery) => `${delivery.target} ${delivery.state}`)
      .sort();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const traffic = watchApiRequests(page);
    const asked = page.waitForResponse(
      (response) => new URL(response.url()).pathname === "/api/v1/agents/known"
    );
    await page.goto(`/issues/${host.key}/conversation`);
    const card = await expandedComment(page, comment.id);
    const linkTo = (session: string) =>
      card.getByRole("link", { exact: true, name: `dispatch://agent/${session}` });
    const anyLinkTo = (session: string) => card.locator(`a[href*="${session}"]`);
    const deliveries = card.getByRole("list", { exact: true, name: "Mention deliveries" });
    const recipient = (session: string) =>
      deliveries.locator(`[data-agent-name="${session}"]`).first();
    await expectQueriesSettled(page, traffic, () => asked);
    expect(await mentionStates(), "the mentions while the bus is silent").toEqual([
      `session:${unknown} pending`,
      `session:${stopped} pending`,
    ]);
    for (const address of addresses) {
      await expect.soft(card).toContainText(address);
    }
    await expect.soft(linkTo(unknown), "the unknown session, its mention pending").toHaveCount(0);
    await expect.soft(linkTo(stopped), "the stopped session, its mention pending").toHaveCount(0);
    for (const session of [unknown, stopped]) {
      await expect.soft(recipient(session)).toBeVisible();
      await expect
        .soft(anyLinkTo(session), `any link to ${session}, its mention pending`)
        .toHaveCount(0);
    }

    await setSessionRecord(unknown, "absent");
    await setSessionRecord(stopped, "present");
    await expect
      .poll(mentionStates, {
        message: "the relay did not settle the mentions after the bus answered again",
        timeout: 0,
      })
      .toEqual([`session:${unknown} failed`, `session:${stopped} queued`]);
    await expect(linkTo(stopped), "the stopped session, its mention kept for it").toHaveCount(1);
    await expect(linkTo(unknown), "the unknown session, its mention failed").toHaveCount(0);
    await expect(card).toContainText(`dispatch://agent/${unknown}`);
    await expect(
      deliveries.locator(`a[href="/agents/${stopped}/live"]`).first(),
      "the stopped session on its delivery line"
    ).toBeVisible();
    await expect.soft(recipient(unknown)).toBeVisible();
    await expect
      .soft(anyLinkTo(unknown), "any link to the unknown session, its mention failed")
      .toHaveCount(0);

    await page.reload();
    await expandedComment(page, comment.id);
    await expect(linkTo(stopped), "the stopped session after a reload").toHaveCount(1);
    await expect.soft(recipient(unknown)).toBeVisible();
    await expect(anyLinkTo(unknown), "any link to the unknown session after a reload").toHaveCount(
      0
    );

    await gotoIssue(page, `/issues/${host.key}?issue_page=new`);
    await openDetails(page);
    await showWholeHistory(page);
    const deliveryLine = (session: string) =>
      page.getByTestId("issue-history").locator(`[data-event-seq] [data-agent-name="${session}"]`);
    await expect(
      deliveryLine(stopped).getByRole("link"),
      "the stopped session on its delivery's line in the history"
    ).toHaveCount(1);
    await expect(deliveryLine(unknown)).toBeVisible();
    await expect(
      deliveryLine(unknown).getByRole("link"),
      "the unknown session on its delivery's line in the history"
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): four page loads, each waiting for the reference to draw the document's name or for
test("a document's address written with its current name, which is not its slug, links, reads as that name and opens the document, in a comment as in a document, and a block named through it reads as its words", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({ project: "CORE", title: "Reference host" });
  const target = await createIssue({ project: "CORE", title: "Warm the cache" });
  const uploaded = await createIssueArtifact(target.key, {
    content: "# Notes\n\nThe cache warms first.\n",
    name: "notes.md",
  });
  expect(uploaded.artifact.slug).toBe("notes-md");
  const renamed = "launch-notes";
  await renameArtifact(uploaded.artifact.id, { name: renamed });
  expect((await getIssueArtifactText(target.key, renamed)).markdown).toContain("warms first");

  const address = `dispatch://${target.key}/artifact/${renamed}`;
  const { markdown } = await getArtifactText(uploaded.artifact.id);
  const line = (await getArtifactBlocks(uploaded.artifact.id)).find((block) =>
    markdown.slice(block.from, block.to).startsWith("The cache warms first.")
  );
  if (line === undefined) {
    throw new Error("setup: the document holds no block for its first line");
  }
  const blockByName = `${address}#b-${line.id}`;
  const blockBySlug = `dispatch://${target.key}/artifact/notes-md#b-${line.id}`;
  const body = `The notes are ${address} now. Their first line is ${blockByName}, which ${blockBySlug} names too.\n`;
  await editArtifact(
    host.primary_artifact_id,
    { ops: [{ after: "end", markdown: body, op: "insert" }] },
    referenceAgent
  );
  const comment = await createComment(host.key, { body }, referenceAgent);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const expectDocumentName = async (scope: Locator) => {
      await expect(scope.getByRole("link", { exact: true, name: renamed })).toHaveCount(1);
      await expect(scope.getByRole("link", { exact: true, name: address })).toHaveCount(0);
      await expect(scope.getByRole("link", { name: /The cache warms first/ })).toHaveCount(1);
      await expect(scope).toContainText(blockByName);
      await expect(scope.getByRole("link", { name: blockByName })).toHaveCount(0);
    };
    const openAndExpectDocument = async (scope: Locator) => {
      await scope.getByRole("link", { exact: true, name: renamed }).click();
      await expect(page).toHaveURL(`/issues/${target.key}/artifacts/${renamed}`);
      await expect(page.getByRole("tab", { name: "Artifacts" })).toHaveAttribute(
        "aria-selected",
        "true"
      );
      const panel = page.locator("#issue-artifacts-panel");
      await expect(panel.getByRole("heading", { exact: true, name: renamed })).toBeVisible();
      await expect(panel).toContainText("The cache warms first.");
      await expect(page.getByText(`No artifact ${renamed} on ${target.key}.`)).toHaveCount(0);
    };

    await page.goto(`/issues/${host.key}/conversation`);
    const commentBody = (await expandedComment(page, comment.id)).locator(RENDERED_BODY).first();
    await expectDocumentName(commentBody);
    await openAndExpectDocument(commentBody);

    await page.goto(`/issues/${host.key}/spec`);
    await expectDocumentName(documentEditor(page));
    await openAndExpectDocument(documentEditor(page));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two page loads, each waiting for the listed session's title before it reads.
test("a session Dispatch holds a record of links though it has ended, a listed one reads as its title, and one nobody held reads as its words", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({ project: "CORE", title: "Reference host" });
  await setLiveSessions([plannerSession]);
  const ended = crypto.randomUUID();
  await createAgentMessage(ended, {
    body: "Before you go: write the hand-off.",
    delivery: "aside",
  });
  const neverHeld = "00000000-0000-4000-8000-000000000001";
  const listed = `dispatch://agent/${plannerSession.session_id}`;
  const endedAddress = `dispatch://agent/${ended}`;
  const neverHeldAddress = `dispatch://agent/${neverHeld}`;
  const body = `The listed one is ${listed} now.\n\nThe ended one was ${endedAddress} once.\n\nAnd ${neverHeldAddress} never was.\n`;
  await editArtifact(
    host.primary_artifact_id,
    { ops: [{ after: "end", markdown: body, op: "insert" }] },
    referenceAgent
  );
  const comment = await createComment(host.key, { body }, referenceAgent);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const expectSessions = async (scope: Locator) => {
      await expect(
        scope.getByRole("link", { exact: true, name: plannerSession.title })
      ).toHaveCount(1);
      await expect
        .soft(scope.getByRole("link", { exact: true, name: endedAddress }))
        .toHaveCount(1);
      await expect.soft(scope).toContainText(neverHeldAddress);
      await expect
        .soft(scope.getByRole("link", { exact: true, name: neverHeldAddress }))
        .toHaveCount(0);
    };

    await page.goto(`/issues/${host.key}/conversation`);
    await expectSessions((await expandedComment(page, comment.id)).locator(RENDERED_BODY).first());

    await page.goto(`/issues/${host.key}/spec`);
    await expectSessions(documentEditor(page));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a pick, a rename that reaches the open page on the shell's 15 s registry poll, and
test("a session renamed after it was picked reads as its new name in the pill and the stored record, and a link in other words keeps them", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({ project: "CORE", title: "Reference host" });
  await setLiveSessions([plannerSession]);
  const address = `dispatch://agent/${plannerSession.session_id}`;
  const renamed = "Planner renamed";
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${host.key}/conversation`);
    const field = commentField(page);
    await pickReference(field, "@", plannerSession.title);
    await expect(field).toHaveValue(`[@${plannerSession.title}](${address})`);
    await field.press("End");
    await field.pressSequentially(` and [${WORDS}](${address})`);
    const composer = page.getByRole("form", { name: "Comment composer" });
    const pills = composer.getByRole("region", { name: "References" }).getByRole("link");
    await expect(pills).toHaveText([`@${plannerSession.title}`]);

    await setLiveSessions([{ ...plannerSession, title: renamed }]);
    await expect(pills).toHaveText([`@${renamed}`], { timeout: 30_000 });

    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/issues/${host.key}/comments`
    );
    await composer.getByRole("button", { exact: true, name: "Send" }).click();
    const stored = (await (await sent).json()) as { body: string; id: string };
    expect(stored.body).toBe(`[@${plannerSession.title}](${address}) and [${WORDS}](${address})`);
    const card = await expandedComment(page, stored.id);
    await expect(card.getByRole("link", { exact: true, name: `@${renamed}` })).toHaveCount(1);
    await expect(card.getByRole("link", { exact: true, name: WORDS })).toHaveCount(1);
    await expect(
      card.getByRole("link", { exact: true, name: `@${plannerSession.title}` })
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two page loads, each waiting for the role's title before it reads the rest.
test("a bare known person reads as their login with no link, an unknown one as written, and a bare role as its token, linked", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({ project: "CORE", title: "Reference host" });
  await userHeaders(PERSON_LOGIN);
  await setLiveSessions([{ ...reviewerSession, roles: [ROLE_TOKEN] }]);
  const person = `dispatch://person/${PERSON_LOGIN}`;
  const body = `Ask ${person}, ${UNKNOWN_PERSON_REFERENCE} and dispatch://role/${ROLE_TOKEN}.`;
  await editArtifact(
    host.primary_artifact_id,
    { ops: [{ after: "end", markdown: body, op: "insert" }] },
    referenceAgent
  );
  const comment = await createComment(host.key, { body }, referenceAgent);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const roleLink = (scope: Locator) => scope.getByRole("link", { exact: true, name: ROLE_TOKEN });

    await page.goto(`/issues/${host.key}/conversation`);
    const card = (await expandedComment(page, comment.id)).locator(RENDERED_BODY).first();
    await expect(roleLink(card)).toHaveAttribute("href", `/agents?role=${ROLE_TOKEN}`);
    await expect(card).toContainText(
      `Ask ${PERSON_LOGIN}, ${UNKNOWN_PERSON_REFERENCE} and ${ROLE_TOKEN}.`
    );
    await expect(card.getByRole("link", { name: PERSON_LOGIN })).toHaveCount(0);
    await expect(card.getByRole("link", { name: UNKNOWN_PERSON_LOGIN })).toHaveCount(0);

    await page.goto(`/issues/${host.key}/spec`);
    const editor = documentEditor(page);
    await expect(roleLink(editor)).toHaveCount(1);
    await expect(editor.locator("span.dispatch-reference")).toHaveText([PERSON_LOGIN]);
    await expect(editor.getByRole("link", { name: PERSON_LOGIN })).toHaveCount(0);
    await expect(editor).toContainText(UNKNOWN_PERSON_REFERENCE);
    await expect(editor.getByRole("link", { name: UNKNOWN_PERSON_LOGIN })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
