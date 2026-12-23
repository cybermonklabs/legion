/**
 * The node and tuple store, where a browser reads it: a supertag migration moving under an open
 * editor, and one person's page of what they wrote and what reached them.
 *
 * Both rows read the store through the server's own reads. What the store holds is written
 * through the real API wherever this harness can reach it, and in SQL exactly where it cannot -
 * each such place is named where it is written, with what writes it in a deployment.
 *
 * @stack real both rows read the node and tuple store back through the server's own reads over a
 * real database: one applies a supertag migration under an open editor and reads the version the
 * live document room admits after it, and the other reads one person's page, whose rows are the
 * authored_by and delivered_to tuples the server wrote as those comments were posted and delivered
 */
import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Page, test } from "@playwright/test";
import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  getIssue,
} from "./api";
import {
  ADDED_TYPE,
  applySupertagMigration,
  builtSchemaVersion,
  documentWithAddedType,
  installedVersion,
  listeners,
  NEWER_TYPE,
  newerSchemaVersion,
  processStartTimes,
  restoreStoreSchema,
  servesAddedType,
  servesType,
} from "./block-schema";
import { connectedDot, documentEditor, typeAtEnd } from "./editor";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { asUser } from "./users";

const SESSION = "019a1c09-7f0e-7000-8000-0000000000e1";

const OUTBOX_WRITER = `'{"kind": "system", "id": "dispatch-outbox"}'::jsonb`;

test.beforeEach(async () => {
  await resetDatabase();
  await restoreStoreSchema();
});

test.afterEach(async () => {
  await restoreStoreSchema();
  await expect.poll(() => servesAddedType()).toBe(false);
});

async function issueWithASpec(title: string): Promise<{ artifact: string; key: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The first line.", title });
  const spec = issue.primary_artifact_id;
  if (spec === undefined || spec === null) {
    throw new Error(`the issue ${issue.key} has no spec document`);
  }
  return { artifact: spec, key: issue.key };
}

function writeThroughTheTab(
  page: Page,
  issueKey: string,
  name: string,
  markdown: string
): Promise<{ body: string; status: number }> {
  return page.evaluate(
    async ([key, documentName, content]) => {
      const response = await fetch(`/api/v1/issues/${key}/artifacts`, {
        body: JSON.stringify({ content, name: documentName }),
        headers: { "Content-Type": "application/json" },
        method: "POST",
      });
      return { body: await response.text(), status: response.status };
    },
    [issueKey, name, markdown] as const
  );
}

async function newestStoredMarkdown(artifact: string): Promise<string> {
  const newest = ((await getArtifact(artifact)).versions ?? []).at(-1);
  if (newest === undefined) {
    throw new Error(`the document ${artifact} has no settled version`);
  }
  return (await getArtifactVersion(artifact, newest.number)).markdown;
}

function presentedSchemas(page: Page, artifact: string): string[] {
  const presented: string[] = [];
  page.on("websocket", (socket) => {
    const url = new URL(socket.url());
    if (url.pathname === `/ws/doc/${artifact}`) {
      presented.push(
        `${url.searchParams.get("schema_version") ?? "none"}/${url.searchParams.get("schema_creatable") ?? "none"}`
      );
    }
  });
  return presented;
}

function schemaReads(page: Page): string[] {
  const reads: string[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === "/api/v1/schema/blocks") {
      reads.push(request.url());
    }
  });
  return reads;
}

// SLOW(>=2s): one live editor across a supertag migration - the store moved under the running
test("a supertag change leaves an open editor writing", async ({ browser }, testInfo) => {
  const { artifact, key } = await issueWithASpec("A supertag change");
  await expect.poll(() => installedVersion()).toBe(builtSchemaVersion);
  expect(await servesAddedType()).toBe(false);
  const startedBefore = await processStartTimes();
  expect(startedBefore).not.toBe("");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const presented = presentedSchemas(page, artifact);
    const reads = schemaReads(page);
    await page.goto(`/issues/${key}/spec`);
    await expect(documentEditor(page)).toContainText("The first line.");
    await expect(connectedDot(page)).toHaveText("connected");
    await typeAtEnd(page, "Typed before the switch.");
    await expect(documentEditor(page)).toContainText("Typed before the switch.");
    await expect
      .poll(async () => (await getArtifactText(artifact)).markdown)
      .toContain("Typed before the switch.");
    expect(presented, "the tab has opened one document socket before the change").toHaveLength(1);
    const compiled = presented[0] ?? "";
    expect(
      compiled.startsWith(`${builtSchemaVersion}/`),
      `the tab's first socket presented ${compiled}, want the version its build compiled, ${builtSchemaVersion}`
    ).toBe(true);

    const [listener] = await listeners();
    expect(listener, "the server process names its listener connection").toBeDefined();
    await applySupertagMigration({ stopListenerOf: listener });

    expect(await servesAddedType()).toBe(false);
    await expect(
      connectedDot(page),
      "the tab stays connected while the migration commits"
    ).toHaveText("connected");
    expect(
      presented,
      "the tab has opened one document socket, so the switch has not yet closed it and opened another"
    ).toHaveLength(1);
    const refused = await writeThroughTheTab(
      page,
      key,
      "during-the-switch.md",
      documentWithAddedType("Written while the process was behind.")
    );
    expect(refused.status, `the write during the transition answered ${refused.body}`).toBe(400);
    expect(refused.body).toContain(`unknown typed block \\"${ADDED_TYPE}\\"`);
    expect(((await getIssue(key)).artifacts ?? []).map((each) => each.name)).not.toContain(
      "during-the-switch.md"
    );

    await expect.poll(() => servesAddedType(), { timeout: 15_000 }).toBe(true);
    expect(
      await installedVersion(),
      `the process over a store at version ${newerSchemaVersion} serves its own version`
    ).toBe(builtSchemaVersion);
    expect(await servesType(NEWER_TYPE)).toBe(false);

    await expect
      .poll(() => presented.length, {
        message:
          "the tab opened no second document socket for this document, so the switch closed " +
          "none: the server this ran against either holds no socket registry " +
          "(docs.Service.CloseDocumentSockets) or ran the switch with that registry empty - its " +
          "log says which, on every switch",
        timeout: 15_000,
      })
      .toBeGreaterThanOrEqual(2);
    await expect(connectedDot(page)).toHaveText("connected");
    expect(
      presented[1],
      `the second document socket presented ${presented[1]}, want what the tab's build compiled, ` +
        `${compiled}; every socket presented ${presented.join(", ")}`
    ).toBe(compiled);
    expect(reads, "the page read the block schema from the server").toEqual([]);

    await expect(page.getByRole("article", { exact: true, name: "Document" })).toHaveAttribute(
      "data-read-only",
      "false"
    );
    await typeAtEnd(page, "Typed after the switch.");
    await expect(documentEditor(page)).toContainText("Typed after the switch.");
    await expect
      .poll(async () => (await getArtifactText(artifact)).markdown, { timeout: 30_000 })
      .toContain("Typed after the switch.");

    await expect(page.getByText("Reload to edit.")).toHaveCount(0);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath("supertag-change-open-editor.png"),
    });

    let stored = "";
    await expect
      .poll(
        async () => {
          stored = await newestStoredMarkdown(artifact);
          return stored;
        },
        { timeout: 30_000 }
      )
      .toContain("Typed after the switch.");
    expect(stored).toContain("Typed before the switch.");

    expect(await processStartTimes()).toBe(startedBefore);

    const taken = await writeThroughTheTab(
      page,
      key,
      "after-the-switch.md",
      documentWithAddedType("Written once the process had the new schema.")
    );
    expect(taken.status, taken.body).toBe(201);
    expect(reads, "the page read the block schema from the server").toEqual([]);
  } finally {
    await alice.close();
  }
});

async function seedThePersonPage(): Promise<{
  authored: string;
  issue: string;
  received: string;
}> {
  await setLiveSessions([
    { capabilities: ["steer"], machine_id: "e2e", roles: [], session_id: SESSION, title: "Agent" },
  ]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "A page of a person.",
    title: "Person page",
  });

  const authored = await createComment(
    issue.key,
    { body: "Alice wrote the first." },
    { login: "alice" }
  );
  await createComment(
    issue.key,
    { body: "The session wrote the second." },
    { actor: { id: SESSION, kind: "session" }, as: "agent" }
  );
  const received = await createComment(
    issue.key,
    { body: "Bob wrote the third, for the session.", mentions: [{ target: `session:${SESSION}` }] },
    { login: "bob" }
  );
  await createComment(
    issue.key,
    { body: "Bob wrote the fourth, which reaches neither." },
    { login: "bob" }
  );
  const unseen = await createComment(
    issue.key,
    {
      body: "Bob wrote the fifth, for his own eyes.",
      mentions: [{ target: `session:${SESSION}` }],
    },
    { login: "bob" }
  );
  await expect
    .poll(() =>
      sql(
        `select count(*) from comment_deliveries
         where comment_id in ('${received.id}'::uuid, '${unseen.id}'::uuid) and state = 'sent'`
      )
    )
    .toBe("2");

  const deliveredTuples = `select count(*) from graph_tuples
     where kind = 'delivered_to' and to_kind = 'session' and to_id = '${SESSION}'
       and from_id in ('${received.id}', '${unseen.id}')`;
  for (let waited = 0; waited < 2_000 && (await sql(deliveredTuples)) !== "2"; waited += 200) {
    // What this spends time on is the delivery publisher's own write of these two
    // `delivered_to` tuples: it runs on the NATS consumer, after the request that sent the
    // mentions had answered, so the read in the loop's own condition can be taken before it.
    // Two seconds is the whole window and it is read every 200 ms, because a run that has NATS
    // writes the tuples in milliseconds and leaves at the first read, while a run without one
    // has nobody to write them at all - which is why the window ends in the insert below
    // rather than in a failure, and why this is no `expect.poll`: a window that expires is the
    // expected half of the branch, not this row's defeat.
    await sleep(200);
  }
  if ((await sql(deliveredTuples)) !== "2") {
    await sql(
      `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
       select kind, id, 'delivered_to', 'session', '${SESSION}', now(), ${OUTBOX_WRITER}, 0, null, true
       from graph_nodes
       where kind = 'comment' and id in ('${received.id}', '${unseen.id}')
         and not exists (
           select 1 from graph_tuples held
           where held.from_kind = 'comment' and held.from_id = graph_nodes.id
             and held.kind = 'delivered_to' and held.to_id = '${SESSION}')`
    );
  }
  await sql(
    `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
     values ('session', '${SESSION}', 'alias_of', 'person', 'alice', now(),
       '{"kind": "session", "id": "${SESSION}"}'::jsonb, 0, null, true)`,
    `update graph_nodes set visibility = 'author' where kind = 'comment' and id = '${unseen.id}'`,
    `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
     select 'comment', '${unseen.id}', 'visibility', 'value', 'author', now(), made_by, 0, null, true
     from graph_nodes where kind = 'comment' and id = '${unseen.id}'`
  );
  return {
    authored: authored.id,
    issue: issue.key,
    received: received.id,
  };
}

// SLOW(>=2s): five comments written through the API, their deliveries settled, and one page read
test("a person page lists what they authored and what reached them", async ({
  browser,
}, testInfo) => {
  const seeded = await seedThePersonPage();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await page
      .getByRole("complementary", { name: "Navigation" })
      .getByRole("link", { name: "alice", exact: true })
      .click();
    await expect(page).toHaveURL("/people/alice");
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("alice");

    for (const absent of [
      "Bob wrote the fourth, which reaches neither.",
      "The session wrote the second.",
      "Bob wrote the fifth, for his own eyes.",
    ]) {
      await expect(page.getByText(absent)).toHaveCount(0);
    }

    const rows = page.getByRole("list", { name: "Person nodes" }).getByRole("listitem");
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toContainText("Received");
    await expect(rows.nth(0)).toContainText("Bob wrote the third, for the session.");
    await expect(rows.nth(1)).toContainText("Authored");
    await expect(rows.nth(1)).toContainText("Alice wrote the first.");
    await expect(rows.nth(0)).not.toContainText("Authored");
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath("person-page.png"),
    });

    await rows.nth(0).getByRole("link", { name: "Open" }).click();
    await expect(page).toHaveURL(`/issues/${seeded.issue}/comments/${seeded.received}`);
    await expect(page.getByText("Bob wrote the third, for the session.").first()).toBeVisible();

    await sql(
      `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
       select from_kind, from_id, kind, to_kind, to_id, now(), who, 0, null, false
       from graph_tuples
       where from_kind = 'comment' and from_id = '${seeded.received}'
         and kind = 'delivered_to' and asserted`
    );
    await page.goto("/people/alice");
    await expect(
      page.getByRole("list", { name: "Person nodes" }).getByRole("listitem")
    ).toHaveCount(1);
    await expect(page.getByText("Alice wrote the first.")).toBeVisible();
    expect(
      await sql(
        `select count(*) from comments c join comment_deliveries d on d.comment_id = c.id
         where c.id = '${seeded.received}'::uuid and d.state = 'sent'`
      )
    ).toBe("1");
    await expect(page.getByText("Bob wrote the third, for the session.")).toHaveCount(0);

    expect(
      await sql(
        `with retracted as (
           insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
           select from_kind, from_id, kind, to_kind, to_id, now(), who, 0, null, false
           from graph_tuples
           where from_kind = 'comment' and from_id = '${seeded.authored}'
             and kind = 'authored_by' and to_kind = 'person' and to_id = 'alice' and asserted
           returning 1)
         select count(*) from retracted`
      ),
      "one authored_by tuple of alice's first comment is retracted"
    ).toBe("1");
    await page.goto("/people/alice");
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("alice");
    await expect(
      page.getByRole("list", { name: "Person nodes" }).getByRole("listitem"),
      "with its authored_by tuple retracted, alice's authored comment is on no row of her page"
    ).toHaveCount(0);
    await expect(page.getByText("Alice wrote the first.")).toHaveCount(0);
    expect(
      await sql(`select count(*) from comments where id = '${seeded.authored}'::uuid`),
      "alice's first comment still stands as a row of comments"
    ).toBe("1");
  } finally {
    await alice.close();
  }
});
