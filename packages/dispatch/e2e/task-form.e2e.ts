/** @stack real the server stores fixture versions, counts their tasks, resolves box quotes and
 *  publishes Markdown writes; Chromium reads the real editor's paste, setMarkdown and version drawing */
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";

import type { BlockSchema } from "@legion/contracts";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  devSignInPath,
  getArtifactText,
  getArtifactVersion,
  getArtifactVersionBlocks,
  getAsk,
  getComment,
  getIssue,
  getIssueAtCut,
  getMessage,
} from "./api";
import { installedSchema, shippedTaskPullRequest } from "./block-schema";
import { connectedDot, documentEditor, paste, pickVersion, typeAtEnd } from "./editor";
import { harnessListeners, harnessSigningKey } from "./harness-listeners";
import { stacksVariable, stackValue } from "./harness-ports";
import { type Harness, startHarness } from "./harness-start";
import { withDatabase } from "./pg-url";
import { dropDatabase, sql, sqlAt } from "./psql";
import { resetDatabase } from "./reset";
import { storeVersion } from "./task-drawing/seed";
import {
  descriptionEditor,
  domTree,
  editorTree,
  expectDrawn,
  openIssueSpec,
  readWithSetMarkdown,
  type TaskFormPages,
  taskFormPages,
} from "./task-form/browser";
import {
  askControlName,
  countTasks,
  type Entry,
  entries,
  expectFormReading,
  type Node,
  near,
  nearNames,
  pasteComparable,
  recordedPaste,
  text,
  trees,
  walk,
  wants,
} from "./task-form/readings";
import { attach, checked, recordFor } from "./task-form/record";
import {
  answered,
  awaitAskReconciliation,
  durableReading,
  isRefusal,
  makePointerTargets,
  publishedWrites,
  storedRows,
  taskBoxReading,
} from "./task-form/storage";
import { expect, type Page, test } from "./test";
import { keepDocumentView } from "./unread-caret";

/** The rows run in `GROUPS` groups, one for each worker of the browser target that runs this file.
 *  A group's rows run in order in one worker (`mode: "default"`), in one database emptied once
 *  before its first row, and read the browser in two pages, each opened by the group's first row
 *  that reads it and each in a signed-in context of its own (`taskFormPages`). Each row's fixture
 *  is an issue of its own, drawn in the Description from the text the priority was made with and
 *  pasted into an issue of its own, so a row reads nothing an earlier row of its group wrote. The
 *  two fixtures whose block pointers name targets (`makePointerTargets`) fall in different
 *  groups. A row that fails ends its worker, and the group's later rows run in a new one, after
 *  the group's reset again and with pages of their own. */
const GROUPS = 4;

/** One fixture row: storage, the API, the published writes and the version drawing of a form, the
 *  live editor's setMarkdown and read-only drawing, and a live paste. */
function readingsRow(entry: Entry, pages: TaskFormPages): void {
  // An already unreadable child does not refuse an edit of its task's words
  // (docs/edits.go:3459-3465); finishBatch reads back the rendered tree, not a new Markdown parse
  // (docs/mutation.go:2344-2366 and docs/edits.go:1500-1507).
  const title =
    entry.name === "near-box-with-words"
      ? `${entry.name} (task-box edit keeps its already unreadable child)`
      : entry.name;
  // SLOW(>=2s): each fixture is read through storage, the API, a live paste and setMarkdown;
  // form rows also post three bodies, draw a version and exercise five published write paths.
  test(`task-form readings:${title}`, async ({ browser }, info) => {
    const record = recordFor(entry);
    try {
      const targets = await makePointerTargets(entry.markdown);
      if (targets.issue !== undefined) record.reads.pointer_targets = targets.pointers;
      const issue = await createIssue({
        force: true,
        parent: targets.issue,
        project: "FORM",
        title: entry.name,
      });
      const id = issue.primary_artifact_id;
      const schema = await installedSchema();
      const types = new Set<string>();
      const stagedTypes: string[] = [];
      // This is findCreatableType's predicate, not a fixture-name exception
      // (typed-block-commands.ts:60-64; block-schema.ts:41-44).
      walk(entry.pm_json, (node) => {
        types.add(node.type);
        const type = schema.types.find((candidate) => candidate.name === node.type);
        if (
          type !== undefined &&
          (type.creatable_since ?? 1) > schema.version &&
          !stagedTypes.includes(type.name)
        ) {
          stagedTypes.push(type.name);
        }
      });
      record.reads.creatability = { schema_version: schema.version, staged_types: stagedTypes };
      const seeded = await storeVersion(
        id,
        entry.markdown,
        stagedTypes.length === 0 ? entry.yjs_update_v1_b64 : undefined
      );
      record.reads.seed = {
        answer: seeded,
        tree_source:
          stagedTypes.length > 0
            ? "stored Markdown only: the build reads this type but cannot create its live tree"
            : "generator update",
      };
      let versionTree: Node | undefined;
      let latestTree: Node | undefined;
      await checked(record, "version", async () => {
        const version = await getArtifactVersion(id, seeded.version.number, trees);
        record.reads.version = version;
        versionTree = version.markdown_tree as Node;
        expect(version.markdown).toBe(entry.markdown);
        expectFormReading(versionTree, entry);
      });
      if (stagedTypes.length === 0) {
        await checked(record, "latest", async () => {
          const latest = await getArtifactText(id, trees);
          record.reads.latest = latest;
          latestTree = latest.markdown_tree as Node;
          expectFormReading(latestTree, entry);
        });
      } else {
        record.reads.latest = {
          not_applicable:
            "the fixture is a stored version; its uncreatable live tree was not seeded",
        };
      }
      await checked(record, "version-blocks", async () => {
        const blocks = await answered(() =>
          getArtifactVersionBlocks(id, seeded.version.number, trees)
        );
        record.reads.version_blocks = blocks;
        // Every near fixture but those whose block HTML Go takes, as taskFormNearRefusesHTML
        // (pmdoc/task_form_test.go) names them.
        const refusedBlocks =
          nearNames.has(entry.name) &&
          ![
            "inline-escaped-box",
            "inline-two-spaces",
            "task-form-typed-plan_role",
            "plan-role-outside-task",
          ].includes(entry.name);
        if ("refused" in blocks) {
          expect(refusedBlocks).toBe(true);
          expect(blocks.code).toBe("DOC_SCHEMA");
          expect(blocks.error).toContain("block HTML");
        } else {
          expect(refusedBlocks).toBe(false);
          expectFormReading(blocks.markdown_tree as Node, entry);
          // VersionBlocks lists typed blocks only, not the version's ordinary headings/lists.
          const typed: string[] = [];
          walk(entry.pm_json, (node) => {
            if (
              [
                "ask",
                "check",
                "decision",
                "plan_task",
                "plan_role",
                "requirement",
                "callout",
              ].includes(node.type)
            ) {
              typed.push(node.type);
            }
          });
          expect((blocks.blocks ?? []).map((block) => block.type)).toEqual(typed);
          for (const block of blocks.blocks ?? []) {
            expect(block.from).toBeGreaterThanOrEqual(0);
            expect(block.to).toBeGreaterThan(block.from);
            expect(block.to).toBeLessThanOrEqual(blocks.markdown.length);
            expect(blocks.markdown.slice(block.from, block.to)).toContain(`:::${block.type}`);
          }
        }
      });
      await checked(record, "progress", async () => {
        const cut = await sql(
          "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
        );
        const current = await getIssue(issue.key, trees);
        const past = await getIssueAtCut(issue.key, cut, trees);
        record.reads.progress = { cut, current, past };
        expect(current.progress.tasks).toEqual(countTasks(entry.pm_json));
        expect(past.progress.tasks).toEqual(countTasks(entry.pm_json));
      });
      if (stagedTypes.length === 0) {
        await checked(record, "task-box", async () => {
          if (types.has("ask")) {
            await awaitAskReconciliation(id, entry, seeded.version.number, record);
          }
          await taskBoxReading(id, entry, record);
        });
        if (entry.name === "task-form-typed-ask") {
          await checked(record, "task-box ordinary-task ask control", async () => {
            const control = fixture(askControlName);
            const controlRecord = recordFor(control);
            record.reads.ask_reconciliation_control = controlRecord;
            const controlIssue = await createIssue({
              force: true,
              project: "FORM",
              title: "Ordinary task before the same ask block",
            });
            const controlId = controlIssue.primary_artifact_id;
            const controlSeed = await storeVersion(
              controlId,
              control.markdown,
              control.yjs_update_v1_b64
            );
            controlRecord.reads.seed = { answer: controlSeed, tree_source: "generator update" };
            await awaitAskReconciliation(
              controlId,
              control,
              controlSeed.version.number,
              controlRecord
            );
            await taskBoxReading(controlId, control, controlRecord);
          });
        }
      } else {
        record.reads.task_box = {
          not_applicable: "a box edit reads the live tree, which this build cannot create",
          version_rows: await storedRows(id),
          live_tree: await durableReading(id),
        };
      }

      const form = wants.get(entry.name);
      if (form !== undefined) {
        await checked(record, "bodies", async () => {
          const comment = await answered(() => createComment(issue.key, { body: entry.markdown }));
          const replyParent = isRefusal(comment)
            ? await createComment(issue.key, { body: fixture("paragraphs").markdown })
            : comment;
          if (isRefusal(comment)) record.bodies.reply_parent = replyParent;
          const reply = await answered(() =>
            createComment(issue.key, { body: entry.markdown, reply_to: replyParent.id })
          );
          const message = await answered(() => createMessage(issue.key, { body: entry.markdown }));
          const bodyRows = [
            {
              name: "comment",
              written: comment,
              read: async (id: string) => {
                const answer = await getComment(id, trees);
                return { answer, tree: answer.comment.body_tree as Node };
              },
            },
            {
              name: "reply",
              written: reply,
              read: async (id: string) => {
                const answer = await getComment(id, trees);
                return { answer, tree: answer.comment.body_tree as Node };
              },
            },
            {
              name: "message",
              written: message,
              read: async (id: string) => {
                const answer = await getMessage(issue.key, id, trees);
                return { answer, tree: answer.message.body_tree as Node };
              },
            },
          ];
          for (const body of bodyRows) {
            record.bodies[body.name] = { write: body.written };
            await checked(record, `body:${body.name}`, async () => {
              // Every body route uses itemblocks.Check; asks deliberately do not
              // (api/decision_block_test.go:321-327; decision_block_route_guard_test.go:48-57).
              if (types.has("ask")) {
                expect(body.written).toHaveProperty("refused");
                if (!isRefusal(body.written)) throw new Error("the ask block in a body was stored");
                expect(body.written.status).toBe(400);
                expect(body.written.code).toBe("DECISION_BLOCK_IN_BODY");
                return;
              }
              if (isRefusal(body.written)) throw new Error(body.written.refused);
              const read = await body.read(body.written.id);
              record.bodies[body.name] = { write: body.written, read: read.answer };
              expectFormReading(read.tree, entry, "body");
            });
          }
          if (types.has("ask")) {
            await checked(record, "body:ask-question", async () => {
              const written = await createAsk(issue.key, {
                question: entry.markdown,
                urgency: "med",
              });
              const read = await getAsk(written.id, trees);
              record.bodies.ask_question = { write: written, read };
              expectFormReading(read.ask.question_tree as Node, entry);
            });
          }
        });
      }
      if (form !== undefined || stagedTypes.length > 0) {
        await checked(record, "published-writes", () =>
          publishedWrites(entry, issue.key, record, stagedTypes, targets.issue)
        );
        await checked(record, "DisplayVersion drawing", async () => {
          const page = await pages.issue(browser);
          await openIssueSpec(page, issue.key);
          await pickVersion(page, seeded.version.number);
          const editor = page
            .getByRole("region", {
              exact: true,
              name: `Document version ${seeded.version.number}`,
            })
            .getByRole("textbox", { name: "Document editor" });
          await expect(editor).toBeVisible();
          record.reads.display_version = {
            text: await editor.innerText(),
            tree: await domTree(editor),
          };
          await expectDrawn(editor, entry.pm_json);
        });
      }

      await checked(record, "setMarkdown and read-only drawing", async () => {
        const page = await pages.editor(browser);
        const loaded = await readWithSetMarkdown(
          page,
          entry,
          stagedTypes.length > 0 ? versionTree : form === undefined ? undefined : latestTree
        );
        record.reads.setMarkdown = loaded;
        if (stagedTypes.length > 0) {
          expect(loaded.refusal).toBe(
            `Error: this editor cannot create typed block "${stagedTypes[0]}" yet`
          );
        } else {
          expect(loaded.refusal).toBeUndefined();
          expectFormReading(loaded.tree, entry);
        }
        if (form !== undefined || stagedTypes.length > 0) {
          const source = stagedTypes.length > 0 ? "DisplayVersion" : "DisplayLatest";
          record.reads.read_only_source = { mode: source, version: seeded.version.number };
          expect(loaded.readOnly, `the read-only editor drew the ${source} tree`).toBeDefined();
          if (loaded.readOnly === undefined) throw new Error(`no ${source} tree was drawn`);
          expectFormReading(loaded.readOnly.tree, entry);
          await expectDrawn(descriptionEditor(page), entry.pm_json);
        }
      });
      await checked(record, "plain-text paste", async () => {
        const page = await pages.issue(browser);
        const empty = await createIssue({
          force: true,
          project: "FORM",
          title: `Paste ${entry.name}`,
        });
        const editor = await openIssueSpec(page, empty.key);
        await keepDocumentView(page);
        const beforePaste = await editorTree(page);
        expect(text(beforePaste)).toBe("");
        const errors: string[] = [];
        const onError = (error: Error) => errors.push(error.message);
        page.on("pageerror", onError);
        try {
          await editor.focus();
          await paste(page, { html: "", text: entry.markdown });
          record.reads.paste = { errors, tree: await editorTree(page) };
          if (stagedTypes.length > 0) {
            const refusal = `this editor cannot create typed block "${stagedTypes[0]}" yet`;
            await expect.poll(() => errors).toContain(refusal);
            expect(await editorTree(page)).toEqual(beforePaste);
          } else {
            const oracle = recordedPaste(entry, schema);
            const expected = pasteComparable(oracle.tree, oracle.sourceIds, schema);
            record.reads.paste = {
              errors,
              tree: await editorTree(page),
              oracle: { tree: oracle.tree, differences: oracle.differences },
            };
            await expect
              .poll(async () => pasteComparable(await editorTree(page), oracle.sourceIds, schema))
              .toEqual(expected);
            const tree = await editorTree(page);
            record.reads.paste = {
              errors,
              tree,
              oracle: { tree: oracle.tree, differences: oracle.differences },
            };
            expectFormReading(tree, entry, "paste");
          }
        } finally {
          page.off("pageerror", onError);
        }
      });
      expect(
        record.failures,
        "each recorded reading and write must satisfy its own assertion"
      ).toEqual({});
    } finally {
      await attach(info, record);
    }
  });
}

const controls = [
  ...near
    .filter(
      ({ name }) =>
        name.startsWith("next-line-") || ["near-escaped-box", "inline-escaped-box"].includes(name)
    )
    .map((entry) => ({
      entry,
      form: fixture(
        entry.name.startsWith("next-line-")
          ? entry.name.replace("next-line", "task-form")
          : "task-form-tab"
      ),
    })),
  ...entries
    .filter(({ name }) => name.startsWith("task-form-noblank-") && !name.includes("nested-task"))
    .map((entry) => ({
      entry,
      form: fixture(entry.name.replace("noblank", "blank")),
    })),
];
// Four controls to a row: one control's step took 593 to 695 ms on the fastest runner measured and
// 1,981 to 3,980 ms on the slowest when each control loaded an editor of its own, so a row of one
// straddled the slow-row band across runners. A short last row joins the row before it.
const CONTROLS_PER_ROW = 4;
const controlRows: (typeof controls)[] = [];
for (const control of controls) {
  const last = controlRows.at(-1);
  if (last === undefined || last.length === CONTROLS_PER_ROW) controlRows.push([control]);
  else last.push(control);
}
if ((controlRows.at(-1)?.length ?? 0) < CONTROLS_PER_ROW && controlRows.length > 1) {
  controlRows.at(-2)?.push(...(controlRows.pop() ?? []));
}

/** One row of controls: each loads a near fixture that is not a form with setMarkdown, from the
 *  text the priority was made with, and the form assertion must reject its reading. */
function controlRow(row: readonly (typeof controls)[number][], pages: TaskFormPages): void {
  test(`task-form control:near:${row.map(({ entry }) => entry.name).join("+")}`, async ({
    browser,
  }, info) => {
    for (const { entry, form } of row) {
      await test.step(entry.name, async () => {
        const record = recordFor(entry);
        try {
          const loaded = await readWithSetMarkdown(await pages.editor(browser), entry);
          const control = {
            ...loaded,
            asserted_form: form.name,
            rejection: null as string | null,
          };
          record.reads.control = control;
          expect(loaded.refusal).toBeUndefined();
          expect(() => {
            try {
              expectFormReading(loaded.tree, form);
            } catch (error) {
              control.rejection = error instanceof Error ? error.message : String(error);
              throw error;
            }
          }, "the form assertion must reject the non-form tree").toThrow();
        } finally {
          await attach(info, record);
        }
      });
    }
  });
}

/** Every row of the file in its order, each declared into the group it falls in, the rows dealt
 *  to the groups in turn. */
const rows: ((pages: TaskFormPages) => void)[] = [
  ...entries.map((entry) => (pages: TaskFormPages) => readingsRow(entry, pages)),
  ...controlRows.map((row) => (pages: TaskFormPages) => controlRow(row, pages)),
];
for (let group = 0; group < GROUPS; group++) {
  test.describe(() => {
    test.describe.configure({ mode: "default" });
    test.use({
      // No reset before each row: the group's `beforeAll` empties the database once.
      // biome-ignore lint/correctness/noEmptyPattern: the override takes no fixture.
      freshDatabase: async ({}, use) => {
        await use(undefined);
      },
    });
    const pages = taskFormPages();
    test.beforeAll(async () => {
      await resetDatabase();
      await createProject({ key: "FORM", name: "Task forms" });
    });
    test.afterAll(() => pages.close());
    for (const [index, row] of rows.entries()) if (index % GROUPS === group) row(pages);
  });
}

async function createTaskPullRequestDatabase() {
  const stackDatabase = stackValue(process.env, "DATABASE_URL");
  if (!stackDatabase) throw new Error("task-form requires the stack's DATABASE_URL");
  const admin = withDatabase(stackDatabase, "postgres");
  const name = `dispatch_task_pull_request_${randomUUID().replaceAll("-", "")}`;
  const url = withDatabase(stackDatabase, name);
  await sqlAt(admin, [`create database ${name}`]);
  return { admin, name, url };
}

/** Starts either mode over the row's own database, using the same test key across restarts. */
async function startTaskPullRequestServer(database: string, mode: "on" | "off", logDir: string) {
  const dispatch = harnessListeners.find(({ key }) => key === "dispatch");
  if (dispatch === undefined) throw new Error("task-form requires a single-process stack");
  return startHarness({
    env: {
      [stacksVariable]: "",
      DATABASE_URL: database,
      DISPATCH_E2E_AGENT_SECRETS_URL: "",
      DISPATCH_E2E_CREATE_TASK_PULL_REQUEST: mode === "on" ? "on" : "",
      DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: harnessSigningKey,
      DISPATCH_E2E_EMBEDDER: "",
      DISPATCH_E2E_FILE_STORE_ENDPOINT: "",
      DISPATCH_E2E_NATS_URLS: "",
      DISPATCH_E2E_PORT: "",
      DISPATCH_E2E_SERVER_URL: "",
      DISPATCH_E2E_STACK_COUNT: stackValue(process.env, "DISPATCH_E2E_STACK_COUNT") ?? "",
      FAKE_ENVOY_PORT: stackValue(process.env, "FAKE_ENVOY_PORT") ?? "",
      FAKE_GITHUB_PORT: stackValue(process.env, "FAKE_GITHUB_PORT") ?? "",
    },
    listeners: [dispatch],
    logDir,
  });
}

async function taskPullRequests(page: Page): Promise<string[]> {
  const values: unknown[] = [];
  walk(await editorTree(page), (node) => {
    if (node.type === "plan_task") values.push(node.attrs?.pull_request);
  });
  return values.map(String).sort();
}

async function openTaskPullRequestSpec(page: Page, path: string, mode: "off" | "on") {
  const [socket] = await Promise.all([
    page.waitForEvent("websocket", (socket) =>
      new URL(socket.url()).pathname.startsWith("/ws/doc/")
    ),
    page.goto(path),
  ]);
  await expect(page.locator('meta[name="dispatch-create-task-pull-request"]')).toHaveAttribute(
    "content",
    mode
  );
  expect(new URL(socket.url()).searchParams.get("schema_creatable")).toBe(
    mode === "on" ? "20" : "18"
  );
  const editor = documentEditor(page);
  await expect(editor).toBeEditable();
  await expect(connectedDot(page)).toHaveText("connected");
  await keepDocumentView(page, editor);
  return editor;
}

// SLOW(>=2s): starts both boot modes, opens live editors and waits for persisted edits.
test("a task pull request survives a prose edit, and a paste puts one into a new task", async ({
  browser,
  page,
}, info) => {
  // A deployed run uses its supplied server, which must already enable creation for this row.
  const database = process.env.PLAYWRIGHT_BASE_URL
    ? undefined
    : await createTaskPullRequestDatabase();
  const current: { harness: Harness | undefined; page: Page } = { harness: undefined, page };
  const login = "alice@example.com";
  const boot = async (url: string, mode: "on" | "off") => {
    const harness = await startTaskPullRequestServer(
      url,
      mode,
      info.outputPath(`task-pull-request-${mode}`)
    );
    current.harness = harness;
    const baseUrl = `http://127.0.0.1:${harness.env.DISPATCH_E2E_PORT}`;
    current.page = await browser.newPage({ baseURL: baseUrl });
    const signIn = await current.page.request.get(devSignInPath(login), { maxRedirects: 0 });
    expect(signIn.status()).toBe(302);
    return { as: "agent", baseUrl } as const;
  };
  try {
    const on = database === undefined ? undefined : await boot(database.url, "on");
    const writer = current.page;
    const shipped = shippedTaskPullRequest();
    const pullRequestAttribute = async () => {
      const response = await writer.request.get("/api/v1/schema/blocks");
      await expect(response).toBeOK();
      const schema = (await response.json()) as BlockSchema;
      expect(shipped.creatable_since).toBeLessThanOrEqual(schema.version);
      return schema.types.find(({ name }) => name === "plan_task")?.attributes.pull_request;
    };
    await expect
      .poll(pullRequestAttribute, {
        message: "Dispatch serves the plan task pull request attribute this build creates",
      })
      .toMatchObject(shipped);

    await createProject(
      { key: "FORM", name: "Task forms", ...(on === undefined ? {} : { default_assignee: login }) },
      on
    );
    const title = "Preserve the task's pull request";
    const markdown = readFileSync(
      new URL(
        "../../envoy/internal/dispatch/pmdoc/testdata/plan-with-pull-request.md",
        import.meta.url
      ),
      "utf8"
    );
    const issue = await createIssue({ project: "FORM", title, spec: markdown }, on);
    const id = issue.primary_artifact_id;
    const spec = `/issues/${issue.key}/spec`;
    const editor = await openTaskPullRequestSpec(writer, spec, "on");
    await expect.poll(() => taskPullRequests(writer)).toEqual(["acme/widgets#41"]);
    await editor.getByText("Original prose.", { exact: true }).click();
    await editor.press("End");
    await writer.keyboard.insertText(" Edited.");
    await expect
      .poll(async () => (await getArtifactText(id, on)).markdown)
      .toContain("Original prose. Edited.");
    expect((await getArtifactText(id, on)).markdown).toContain('pull_request="acme/widgets#41"');

    const errors: string[] = [];
    const onError = (error: Error) => errors.push(error.message);
    writer.on("pageerror", onError);
    try {
      await paste(writer, {
        html: "",
        text: markdown
          .replace("#imported", "#pasted")
          .replace("acme/widgets#41", "acme/widgets#42"),
      });
      await expect
        .poll(() => taskPullRequests(writer))
        .toEqual(["acme/widgets#41", "acme/widgets#42"]);
      await expect
        .poll(async () => (await getArtifactText(id, on)).markdown)
        .toContain('pull_request="acme/widgets#42"');
      expect(errors).toEqual([]);
    } finally {
      writer.off("pageerror", onError);
    }

    if (database !== undefined) {
      await writer.close();
      await current.harness?.stop();
      current.harness = undefined;
      const off = await boot(database.url, "off");
      const reader = current.page;
      await openTaskPullRequestSpec(reader, spec, "off");
      await expect
        .poll(() => taskPullRequests(reader))
        .toEqual(["acme/widgets#41", "acme/widgets#42"]);
      await typeAtEnd(reader, "Still editable.");
      await expect
        .poll(async () => (await getArtifactText(id, off)).markdown)
        .toContain("Still editable.");
      const beforePaste = await editorTree(reader);
      const [refusal] = await Promise.all([
        reader.waitForEvent("pageerror"),
        paste(reader, {
          html: "",
          text: markdown
            .replace("#imported", "#withheld")
            .replace("acme/widgets#41", "acme/widgets#43"),
        }),
      ]);
      expect(refusal.message).toBe(
        'this editor cannot write "acme/widgets#43" into typed block "plan_task" attribute "pull_request" yet'
      );
      expect(await editorTree(reader)).toEqual(beforePaste);
      const stored = (await getArtifactText(id, off)).markdown;
      expect(stored).toContain('pull_request="acme/widgets#41"');
      expect(stored).toContain('pull_request="acme/widgets#42"');
      expect(stored).not.toContain('pull_request="acme/widgets#43"');
    }
  } finally {
    try {
      if (current.page !== page && !current.page.isClosed()) await current.page.close();
    } finally {
      try {
        await current.harness?.stop();
      } finally {
        if (database !== undefined) await dropDatabase(database.admin, database.name);
      }
    }
  }
});
