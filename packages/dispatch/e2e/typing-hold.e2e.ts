/** @stack real the server closes a document's connection as its block schema changes, refuses an
 *  update, admits a page read-only and closes an issue, and stores every value a key of the page
 *  can write
 */
import { randomUUID } from "node:crypto";

import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts";
import type { Y } from "@legion/proof-editor/sync-wire";

import {
  createIssue,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactText,
  getIssue,
  patchIssue,
  requestApproval,
} from "./api";
import { expectHosted } from "./ask-blocks-rows";
import {
  newerSchemaVersion,
  restoreStagedType,
  servedStagedCreatableSince,
  shippedStagedCreatableSince,
  stageType,
} from "./block-schema";
import { refusalCloses } from "./document-checks";
import {
  blockId,
  connectedDot,
  type DocumentTransport,
  documentEditor,
  documentTransport,
  installEditorHandles,
  openSpec,
  placeCaret,
} from "./editor";
import { nextFrames } from "./frames";
import { gotoIssue, phase } from "./issue-page";
import { blockNode, focusRow } from "./issue-page-g";
import { composerField } from "./issue-page-l";
import { issueHeader } from "./issue-page-p";
import { sql } from "./psql";
import { expect, type Page, type Request, test } from "./test";

const TITLE = "Typing hold";
const SPEC = "# Notes\n\nFirst line.\n\nLast line.\n";
const ROW_SPEC =
  ':::callout{#summary kind="note"}\nIssue summary.\n:::\n\n:::callout{#note kind="note"}\nLast line.\n:::\n';
const SENTENCE = "testing\nThe quick brown fox jumps over 13 lazy dogs, 24567890.";

async function shipStagedType(): Promise<void> {
  await restoreStagedType();
  await expect.poll(() => servedStagedCreatableSince()).toBe(shippedStagedCreatableSince());
}

test.beforeEach(shipStagedType);
test.afterEach(shipStagedType);

interface Opened {
  readonly artifactId: string;
  readonly key: string;
  readonly transport: DocumentTransport;
}

async function issueValues(key: string) {
  const { blocked_by, labels, priority, status, title } = await getIssue(key);
  return { blocked_by, labels, priority, status, title };
}

async function typeInTheText(page: Page, artifactId: string, line: string): Promise<void> {
  await placeCaret(page, "after", line);
  await page.keyboard.type(" Typed.");
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown)
    .toContain(`${line} Typed.`);
}

async function openWithCaret(page: Page, spec = SPEC, line = "Last line."): Promise<Opened> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: TITLE });
  await installEditorHandles(page);
  const transport = await documentTransport(page);
  await openSpec(page, issue.key, line);
  await typeInTheText(page, issue.primary_artifact_id, line);
  return { artifactId: issue.primary_artifact_id, key: issue.key, transport };
}

async function switchTheSchema(transport: DocumentTransport): Promise<void> {
  await stageType();
  await expect.poll(() => servedStagedCreatableSince()).toBe(newerSchemaVersion);
  await expect
    .poll(
      () =>
        transport
          .closes()
          .some(({ by, code }) => by === "server" && code === DOCUMENT_SCHEMA_CLOSE_CODE),
      "the schema's switch closed the connection"
    )
    .toBe(true);
}

async function loseTheEditor(page: Page, transport: DocumentTransport): Promise<void> {
  transport.hold();
  await switchTheSchema(transport);
  await expect(documentEditor(page)).toHaveCount(0);
}

const LAYERS = '[role="dialog"], [role="menu"], [role="listbox"], dialog[open]';

async function changesNothing(page: Page, key: string, act: () => Promise<void>): Promise<void> {
  await nextFrames(page);
  const writes: Request[] = [];
  const note = (request: Request) => {
    if (
      request.method() !== "GET" &&
      /^\/api\/v\d+\/(?:artifacts|asks|issues|me\/issues)\b/u.test(new URL(request.url()).pathname)
    ) {
      writes.push(request);
    }
  };
  const before = await issueValues(key);
  const at = page.url();
  const layers = await page.locator(LAYERS).count();
  const focused = await page.evaluateHandle(() => document.activeElement);
  page.on("request", note);
  await act();
  await nextFrames(page);
  await nextFrames(page);
  page.off("request", note);
  await Promise.all(writes.map((request) => request.response()));
  expect(await issueValues(key), "the issue's values").toEqual(before);
  expect(
    writes.map((request) => `${request.method()} ${new URL(request.url()).pathname}`),
    "the page's writes"
  ).toEqual([]);
  expect(page.url(), "the page's address").toBe(at);
  expect(await page.locator(LAYERS).count(), "the open dialogs and menus").toBe(layers);
  expect(
    await focused.evaluate((element) => document.activeElement === element),
    "the focus stays where it was"
  ).toBe(true);
}

interface PostRead {
  readonly nodes: readonly { readonly id: string; readonly kind: string; readonly state: string }[];
}

async function postsOf(page: Page, key: string): Promise<string[]> {
  const read = await page.request.get(`/api/v2/issues/${key}/tree?view=conversation`);
  expect(read.status()).toBe(200);
  return ((await read.json()) as PostRead).nodes
    .filter(({ kind }) => kind === "comment")
    .map(({ state }) => state);
}

const KEYS_OF_THE_PAGE: readonly { readonly keys: readonly string[]; readonly words?: string }[] = [
  { keys: ["2"] },
  { keys: ["e"], words: "word" },
  { keys: ["c"], words: "word" },
  { keys: ["s", "b"] },
  { keys: ["g", "i"] },
  { keys: ["Space"] },
  { keys: ["Enter"] },
  { keys: ["Control+k"], words: "word" },
  { keys: ["Control+z", "u"] },
  { keys: ["Home", "Meta+ArrowLeft", "Alt+ArrowLeft", "Control+ArrowLeft"] },
  { keys: ["Backspace", "Alt+Backspace", "Control+Backspace", "Control+Delete"] },
  { keys: [], words: "so\n" },
  { keys: [], words: "/close issue\n" },
  { keys: [], words: SENTENCE },
  { keys: ["Escape"] },
];

// SLOW(>=2s): a post is written, the document's connection closes, and every key is compared.
test("no key that acts on an issue page acts while the document is gone for ten seconds, and a click brings the text back", async ({
  page,
}) => {
  await page.clock.install();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: SPEC, title: TITLE });
  const transport = await documentTransport(page);
  await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
  await expect(page.getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.type("A post.");
  await page.keyboard.press("Escape");
  await expect.poll(() => postsOf(page, issue.key)).toEqual(["live"]);
  await page.getByRole("tab", { name: "Spec" }).click();
  await expect(connectedDot(page)).toHaveText("connected");
  await typeInTheText(page, issue.primary_artifact_id, "Last line.");

  await loseTheEditor(page, transport);
  await page.clock.fastForward(10_000);
  for (const { keys, words = "" } of KEYS_OF_THE_PAGE) {
    await test.step(JSON.stringify([...keys, words]), () =>
      changesNothing(page, issue.key, async () => {
        for (const pressed of keys) await page.keyboard.press(pressed);
        await page.keyboard.type(words);
      })
    );
  }
  expect(await postsOf(page, issue.key), "the person's post").toEqual(["live"]);

  await transport.release();
  await documentEditor(page).getByText("Last line. Typed.").click();
  await page.keyboard.press("End");
  await page.keyboard.type(" Then more.");
  await expect
    .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
    .toContain("Last line. Typed. Then more.");
});

const olderProcess = randomUUID();

test.afterEach(async () => {
  await sql(`delete from server_processes where instance = '${olderProcess}'`);
});

async function admitReadOnly(page: Page, transport: DocumentTransport): Promise<void> {
  await sql(
    `insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
     select '${olderProcess}', signing_keys, now() + interval '1 hour', owner_lock_protocol
     from server_processes order by heartbeat_at desc limit 1`
  );
  await transport.sever();
  await expect(page.getByText("Reload to edit.")).toBeVisible();
}

const CAUSES: readonly {
  readonly name: string;
  readonly come: (page: Page, opened: Opened) => Promise<void>;
}[] = [
  {
    come: async (page, { transport }) => {
      transport.hold();
      await documentEditor(page).evaluate((dom) => {
        const view = window.__dispatchEditorHandles?.get(dom)?.view;
        const states = view?.state as unknown as Record<string, { doc?: Y.Doc } | undefined>;
        const fragment = states["y-sync$"]?.doc?.getXmlFragment("prosemirror");
        const block = fragment?.get(0);
        if (fragment === undefined || block === undefined) {
          throw new Error("the page's document editor holds no Yjs document");
        }
        const Element = block.constructor as new (name: string) => Y.XmlElement;
        fragment.insert(fragment.length, [new Element("never_admitted")]);
      });
      await expect
        .poll(() => refusalCloses(transport).length, "the server refused the update")
        .toBeGreaterThan(0);
      await expect(documentEditor(page)).toHaveCount(0);
    },
    name: "the server refused an update",
  },
  {
    come: (page, { transport }) => admitReadOnly(page, transport),
    name: "it was admitted read-only",
  },
  {
    come: async (page, { key }) => {
      await patchIssue(key, { status: "done" }, { login: "bob" });
      await expect(
        page.getByText("This issue is closed. Its document is read-only.")
      ).toBeVisible();
    },
    name: "somebody else closed the issue",
  },
];

for (const { come, name } of CAUSES) {
  // SLOW(>=2s): the document's connection ends, and most causes open a new one.
  test(`a sentence typed on into a document that takes no text, since ${name}, changes nothing`, async ({
    page,
  }) => {
    const opened = await openWithCaret(page);
    await come(page, opened);
    await changesNothing(page, opened.key, () => page.keyboard.type(SENTENCE));
  });
}

async function rebuildTheEditor(page: Page, transport: DocumentTransport): Promise<void> {
  const editor = await documentEditor(page).elementHandle();
  await switchTheSchema(transport);
  await expect
    .poll(() => editor?.evaluate((root) => root.isConnected), "the page took its editor down")
    .toBe(false);
  await expect(documentEditor(page)).toContainText("Last line. Typed.");
  await expect(connectedDot(page)).toHaveText("connected");
}

// SLOW(>=2s): the document's connection closes and the page builds its editor again.
test("a key in the task in which the editor leaves the page, and a sentence once it is built again, change nothing", async ({
  page,
}) => {
  const { key, transport } = await openWithCaret(page);
  await documentEditor(page).evaluate((root) => {
    const leaving = new MutationObserver(() => {
      if (root.isConnected) return;
      leaving.disconnect();
      (document.activeElement ?? document.body).dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, code: "Digit2", key: "2" })
      );
    });
    leaving.observe(document.body, { childList: true, subtree: true });
  });
  await rebuildTheEditor(page, transport);
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  expect(await issueValues(key), "the key in the editor's last task").toMatchObject({
    priority: null,
  });
});

async function openRowSpec() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ROW_SPEC,
    title: TITLE,
  });
  await requestApproval(issue.primary_artifact_id, { summary: "Read it." });
  const { slug } = await getArtifact(issue.primary_artifact_id);
  return { artifactId: issue.primary_artifact_id, key: issue.key, slug };
}

async function typeInTheRow(
  page: Page,
  { artifactId, key, slug }: Awaited<ReturnType<typeof openRowSpec>>
): Promise<DocumentTransport> {
  const transport = await documentTransport(page);
  await gotoIssue(page, `/issues/${key}/conversation`);
  await focusRow(page, blockNode(slug, "note"));
  await page.keyboard.press("Enter");
  await expect(documentEditor(page)).toBeFocused();
  await typeInTheText(page, artifactId, "Last line.");
  return transport;
}

// SLOW(>=2s): the outline page opens with a request for approval, and the connection closes.
test("a focus that the page moves to Approve or into a field ends no hold, and nothing is pressed or written there", async ({
  browser,
}) => {
  await phase(browser, openRowSpec, async (page, seeded) => {
    const transport = await typeInTheRow(page, seeded);
    const { artifactId, key } = seeded;
    const before = await issueValues(key);
    await page.keyboard.down("Space");
    await loseTheEditor(page, transport);

    const approve = issueHeader(page).getByRole("button", { exact: true, name: "Approve" });
    await approve.evaluate((element: HTMLElement) => element.focus());
    await expect(approve).toBeFocused();
    await changesNothing(page, key, async () => {
      await page.keyboard.up("Space");
      for (const pressed of ["a", "Space", "Enter"]) await page.keyboard.press(pressed);
    });
    expect((await getArtifact(artifactId)).approval?.state).toBe("awaiting");

    const field = composerField(page);
    const cdp = await page.context().newCDPSession(page);
    for (const [name, write] of [
      ["keys", () => page.keyboard.type(SENTENCE)],
      ["text without a key", () => page.keyboard.insertText("dictated")],
      [
        "a paste",
        () =>
          field.evaluate((element) => {
            const clipboardData = new DataTransfer();
            clipboardData.setData("text/plain", "pasted");
            element.dispatchEvent(
              new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData })
            );
          }),
      ],
      [
        "a composition",
        () =>
          cdp.send("Input.imeSetComposition", { selectionEnd: 2, selectionStart: 2, text: "かな" }),
      ],
    ] as const) {
      await field.evaluate((element: HTMLElement) => element.focus());
      await expect(field).toBeFocused();
      await write();
      await nextFrames(page);
      await expect(field, `the field after ${name}`).toHaveValue("");
    }
    expect(await issueValues(key)).toEqual(before);
  });
});

// SLOW(>=2s): the document's connection closes.
test("the first key of a chord, pressed just before the text takes the keys, waits for no second one", async ({
  page,
}) => {
  const { key, transport } = await openWithCaret(page);
  await page.getByRole("tab", { name: "Spec" }).click();
  await page.keyboard.press("g");
  await placeCaret(page, "after", "Last line. Typed.");
  await loseTheEditor(page, transport);
  await changesNothing(page, key, () => page.keyboard.press("i"));
});

// SLOW(>=2s): the document's connection closes, and its paragraph is deleted before it is back.
test("a sentence typed on after somebody else deleted the cursor's paragraph is written nowhere", async ({
  page,
}) => {
  const { artifactId, key, transport } = await openWithCaret(page);
  const paragraph = await blockId(artifactId, "Last line. Typed.");
  await loseTheEditor(page, transport);
  await editArtifact(artifactId, { ops: [{ block: paragraph, op: "delete" }] }, { as: "agent" });
  await transport.release();
  await expect(documentEditor(page)).toContainText("First line.");
  await expect(connectedDot(page)).toHaveText("connected");
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  expect((await getArtifactText(artifactId)).markdown).not.toContain("quick");
});

// SLOW(>=2s): an open decision is drawn in the document, and the connection closes.
test("a sentence typed on after the document with the answer box is gone changes nothing", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: 'Intro.\n\n:::ask{#checks urgency="med" multiple="true"}\nWhich checks run?\n\n- Docs\n- Tests\n:::\n',
    title: TITLE,
  });
  const transport = await documentTransport(page);
  await openSpec(page, issue.key, "Which checks run?");
  const card = await expectHosted(
    documentEditor(page).locator('[data-dispatch-ask-block="checks"]')
  );
  await card.getByRole("checkbox", { exact: true, name: "Other" }).check();
  await card.locator("[data-ask-answer]").click();
  await page.keyboard.type("Both of them");

  await loseTheEditor(page, transport);
  await changesNothing(page, issue.key, () => page.keyboard.type(SENTENCE));
});

for (const { line, lose, name, spec } of [
  {
    line: "cell one",
    lose: loseTheEditor,
    name: "a table of a document that is gone",
    spec: "| A | B |\n| - | - |\n| cell one | cell two |\n",
  },
  {
    line: "Nested item",
    lose: admitReadOnly,
    name: "a nested list of a document that turned read-only",
    spec: "- First item\n  - Nested item\n",
  },
]) {
  // SLOW(>=2s): the document's connection ends, and the issue's priority is written after.
  test(`in ${name} Tab is typing, and Control+M and then Tab lets the page's keys act again`, async ({
    page,
  }) => {
    const { key, transport } = await openWithCaret(page, spec, line);
    await lose(page, transport);
    await changesNothing(page, key, async () => {
      await page.keyboard.press("Tab");
      await page.keyboard.press("Shift+Tab");
      await page.keyboard.type(SENTENCE);
    });
    await page.keyboard.press("Control+m");
    await page.keyboard.press("Tab");
    await page.keyboard.press("1");
    await expect.poll(() => issueValues(key)).toMatchObject({ priority: 1 });
  });
}

// SLOW(>=2s): the document's connection closes, and a new one opens while the person types.
test("a person who clicks into another field while the document is gone writes there before, while and after it comes back", async ({
  page,
}) => {
  const { transport } = await openWithCaret(page);
  await loseTheEditor(page, transport);
  await page.getByTestId("issue-header").getByRole("button", { name: "Edit title" }).click();
  const title = page.getByLabel("Issue title");
  await expect(title).toBeFocused();
  await page.keyboard.press("End");
  await page.keyboard.type(" one");
  await transport.release();
  await page.keyboard.type(" two");
  await expect(documentEditor(page)).toContainText("Last line. Typed.");
  await expect(connectedDot(page)).toHaveText("connected");
  await page.keyboard.type(" three");
  await expect(title).toBeFocused();
  await expect(title).toHaveValue(`${TITLE} one two three`);
});

// SLOW(>=2s): the document's connection closes, and a new one opens after the person tabs on.
test("a person who presses Tab while the document is gone keeps the focus where it went, and the page's keys act", async ({
  page,
}) => {
  const { key, transport } = await openWithCaret(page);
  await loseTheEditor(page, transport);
  await page.keyboard.press("Tab");
  const focused = await page.evaluateHandle(() => document.activeElement);
  expect(await focused.evaluate((element) => element === document.body)).toBe(false);
  await transport.release();
  await expect(documentEditor(page)).toContainText("Last line. Typed.");
  await expect(connectedDot(page)).toHaveText("connected");
  expect(await focused.evaluate((element) => document.activeElement === element)).toBe(true);
  await page.keyboard.press("1");
  await expect.poll(() => issueValues(key)).toMatchObject({ priority: 1 });
});

for (const { lose, name } of [
  { lose: loseTheEditor, name: "is gone" },
  { lose: admitReadOnly, name: "turned read-only" },
]) {
  // SLOW(>=2s): the document's connection ends, and one row opens a new one.
  test(`a click where the text stands ends nothing while the document ${name}, and one beside it lets the page's keys act`, async ({
    page,
  }) => {
    const { key, transport } = await openWithCaret(page);
    const line = documentEditor(page).getByText("Last line. Typed.");
    const stood = await line.boundingBox();
    await lose(page, transport);
    const stands = (await line.count()) === 0 ? stood : await line.boundingBox();
    if (stands === null) throw new Error("the text has no box on the page");
    await page.mouse.click(stands.x + 10, stands.y + stands.height / 2);
    await changesNothing(page, key, async () => {
      for (const pressed of ["s", "d", "2"]) await page.keyboard.press(pressed);
    });

    await page.getByRole("tab", { name: "Spec" }).click();
    await page.keyboard.press("2");
    await expect.poll(() => issueValues(key)).toMatchObject({ priority: 2 });
  });
}

// SLOW(>=2s): the document's connection closes and the page builds its editor again.
test("a person who rests for an hour after the document was built again types nothing into the page", async ({
  page,
}) => {
  await page.clock.install();
  const { key, transport } = await openWithCaret(page);
  await rebuildTheEditor(page, transport);
  await page.clock.fastForward("01:00:00");
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
});

// SLOW(>=2s): the document's connection closes, and the issue's priority is written after.
test("the page's keys act while a document in which nobody has the cursor is gone", async ({
  page,
}) => {
  const { key, transport } = await openWithCaret(page);
  await page.getByRole("tab", { name: "Spec" }).click();
  await loseTheEditor(page, transport);
  await page.keyboard.press("2");
  await expect.poll(() => issueValues(key)).toMatchObject({ priority: 2 });
});

// SLOW(>=2s): two issue pages load, each with its document.
test("a person who leaves the document by the link at the cursor finds the next page's keys free", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const other = await createIssue({ project: "CORE", spec: SPEC, title: "The other issue" });
  const issue = await createIssue({
    project: "CORE",
    spec: `See [the other](dispatch://${other.key}) here.\n`,
    title: TITLE,
  });
  await openSpec(page, issue.key, "here.");
  await placeCaret(page, "after", "the oth");
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("Alt+Enter");
  await expect(page).toHaveURL(new RegExp(`/issues/${other.key}(?:/|$)`, "u"));
  await expect(documentEditor(page)).toContainText("Last line.");
  await page.keyboard.press("1");
  await expect.poll(() => issueValues(other.key)).toMatchObject({ priority: 1 });
});

// SLOW(>=2s): the outline page opens, and the document's connection closes.
test("a person who writes in the reply box beside a document goes on there while it is gone", async ({
  browser,
}) => {
  await phase(browser, openRowSpec, async (page, seeded) => {
    const transport = await typeInTheRow(page, seeded);
    const field = composerField(page);
    await field.click();
    await page.keyboard.type("A reply");
    await switchTheSchema(transport);
    await page.keyboard.type(" that goes on, 2 lines.");
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("A reply that goes on, 2 lines.");
  });
});

declare global {
  interface Window {
    __keysHeard?: { readonly hearer: number; readonly key?: string }[];
    __keysPressed?: KeyboardEvent[];
  }
}

const MODIFIERS = ["Alt", "Control", "Meta", "Shift"];

// SLOW(>=2s): the document's connection closes before the keys are pressed.
test("a held key reaches the page's first listener alone, and the browser keeps its own shortcuts", async ({
  page,
}) => {
  await page.addInitScript(() => {
    window.__keysHeard = [];
    window.__keysPressed = [];
    const add = EventTarget.prototype.addEventListener;
    const remove = EventTarget.prototype.removeEventListener;
    add.call(
      window,
      "keydown",
      (event) => window.__keysPressed?.push(event as KeyboardEvent),
      true
    );
    const wrappers = new WeakMap<object, Map<string, EventListener>>();
    const nameOf = (type: string, options: unknown) => {
      const capture =
        typeof options === "object" && options !== null
          ? (options as AddEventListenerOptions).capture === true
          : options === true;
      return `${type} ${capture}`;
    };
    let registered = 0;
    EventTarget.prototype.addEventListener = function (type, listener, options) {
      if (listener === null || !/^(?:key|beforeinput$|paste$)/u.test(type)) {
        add.call(this, type, listener, options);
        return;
      }
      const byName = wrappers.get(listener) ?? new Map<string, EventListener>();
      wrappers.set(listener, byName);
      const name = nameOf(type, options);
      const hearer = registered;
      registered += 1;
      const wrapper =
        byName.get(name) ??
        function (this: EventTarget, event: Event) {
          window.__keysHeard?.push({
            hearer,
            ...(event instanceof KeyboardEvent ? { key: event.key } : {}),
          });
          if (typeof listener === "function") listener.call(this, event);
          else listener.handleEvent(event);
        };
      byName.set(name, wrapper);
      add.call(this, type, wrapper, options);
    };
    EventTarget.prototype.removeEventListener = function (type, listener, options) {
      const wrapper =
        listener === null ? undefined : wrappers.get(listener)?.get(nameOf(type, options));
      remove.call(this, type, wrapper ?? listener, options);
    };
  });
  const { transport } = await openWithCaret(page);
  expect(
    await page.evaluate(() => new Set(window.__keysHeard?.map(({ hearer }) => hearer)).size),
    "the page's listeners that hear the keys typed into the text"
  ).toBeGreaterThan(3);

  await loseTheEditor(page, transport);
  await page.evaluate(() => {
    window.__keysHeard = [];
    window.__keysPressed = [];
  });
  const kept = ["Control+r", "Control+f", "Control+c", "Control+Shift+t", "Meta+l", "F5"];
  const stopped = [
    ...["a", "u", "Shift+A", "Escape", "Space", "Enter", "ArrowDown", "PageDown", "Alt+Enter"],
    ...["Control+k", "Control+z", "Control+b", "Control+Enter", "Control+Backspace"],
    ...["Control+ArrowLeft", "Alt+ArrowLeft", "Meta+ArrowLeft"],
  ];
  for (const key of [...kept, ...stopped]) await page.keyboard.press(key);
  const { heard, pressed } = await page.evaluate((modifiers) => {
    const held = (key = "") => !modifiers.includes(key);
    return {
      heard: (window.__keysHeard ?? []).filter(({ key }) => held(key)),
      pressed: (window.__keysPressed ?? [])
        .filter(({ key }) => held(key))
        .map(({ defaultPrevented }) => defaultPrevented),
    };
  }, MODIFIERS);
  expect(Object.fromEntries([...kept, ...stopped].map((key, at) => [key, pressed[at]]))).toEqual({
    ...Object.fromEntries(kept.map((key) => [key, false])),
    ...Object.fromEntries(stopped.map((key) => [key, true])),
  });
  expect(heard.length, "the guard hears each key go down and come up").toBeGreaterThan(0);
  expect(
    [...new Set(heard.map(({ hearer }) => hearer))].filter((hearer) => hearer > 3),
    "the listeners that hear a held key beside the four that the page registers first"
  ).toEqual([]);
});
