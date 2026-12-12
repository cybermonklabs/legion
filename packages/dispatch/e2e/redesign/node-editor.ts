import {
  expect,
  type Locator,
  type Page,
  type Request,
  type WebSocketRoute,
} from "@playwright/test";
import { baseUrl } from "../api";
import { withIssuePage } from "../issue-page-option";
import { signIn } from "../users";
import {
  type HeldRequest,
  holdRequest,
  keepPlaces,
  onScreen,
  openView,
  press,
  readProperty,
  recordInput,
  requireCapability,
  root,
  row,
  rowPlaces,
  watchRequests,
  words,
} from "./page";
import type { NodeEditorFixture, Scenario, ScenarioCase, ScenarioSource } from "./scenario-types";

function editable(page: Page): Locator {
  return page.locator('[data-node-editor] [contenteditable="true"]');
}

function status(page: Page): Locator {
  return page.locator('[data-node-editor] [role="status"]');
}

async function setup(page: Page, source: ScenarioSource) {
  await requireCapability(page, source, 3);
  const fixture = await source.load("native");
  expect(fixture.mode).toBe("node");
  const editor = fixture.nodeEditor;
  if (!editor) throw new Error("native capture has no one-node text and transport fixture");
  expect(editor.neighbors.length).toBeGreaterThan(1);
  return { fixture, editor };
}

async function neighbors(source: ScenarioSource, editor: NodeEditorFixture): Promise<unknown[]> {
  return Promise.all(editor.neighbors.map((neighbor) => readProperty(source, neighbor.read)));
}

async function openEditor(page: Page, id: string): Promise<Locator> {
  const target = row(page, id).first();
  await expect(target).toBeVisible();
  await target.focus();
  await page.keyboard.press("Enter");
  const box = editable(page);
  await expect(box).toHaveCount(1);
  await expect(box).toBeFocused();
  await expect(target.locator('[contenteditable="true"]')).toHaveCount(1);
  return box;
}

/** Read the mounted editor's document, including marks and atoms, without changing editor state. */
async function editorContent(box: Locator): Promise<unknown> {
  return box.evaluate((element) => {
    const description = (
      element as Element & {
        pmViewDesc?: { node?: { toJSON(): unknown } };
      }
    ).pmViewDesc;
    if (!description?.node) throw new Error("mounted node editor has no document model");
    return description.node.toJSON();
  });
}

async function caret(box: Locator): Promise<number> {
  return box.evaluate((element) => {
    const selection = window.getSelection();
    if (!selection?.focusNode || !element.contains(selection.focusNode)) {
      throw new Error("caret is outside the node editor");
    }
    const range = document.createRange();
    range.selectNodeContents(element);
    range.setEnd(selection.focusNode, selection.focusOffset);
    return range.toString().length;
  });
}

/** Both transports preserve every real byte. Only their delivery to the reader is delayed. */
async function heldWrite(page: Page, editor: NodeEditorFixture) {
  const first = Promise.withResolvers<Request | null>();
  const answered = Promise.withResolvers<void>();
  const answerGate = Promise.withResolvers<void>();
  let armed = false;
  let forwarded = false;
  let released = false;
  let httpRequest: Request | undefined;
  let httpStatus: number | undefined;
  let httpAnswer: unknown;
  const outgoing: (() => void)[] = [];
  const incoming: (() => void)[] = [];
  const frames: { direction: "sent" | "received"; bytes: number }[] = [];
  let http: HeldRequest | undefined;
  if (editor.transport.kind === "http") {
    const endpoint = editor.transport.write;
    http = await holdRequest(page, `**${endpoint.path}`, endpoint.method, async (route) => {
      const response = await route.fetch();
      httpStatus = response.status();
      httpAnswer = await response.json();
      answered.resolve();
      await answerGate.promise;
      await route.fulfill({ response });
    });
    void http.arrived.then((request) => {
      httpRequest = request;
      first.resolve(request);
    });
  } else {
    await page.routeWebSocket(editor.transport.url, (socket: WebSocketRoute) => {
      const server = socket.connectToServer();
      socket.onMessage((message) => {
        const send = () => server.send(message);
        if (armed) {
          frames.push({ direction: "sent", bytes: message.length });
          first.resolve(null);
          if (!forwarded) outgoing.push(send);
          else send();
        } else send();
      });
      server.onMessage((message) => {
        const receive = () => socket.send(message);
        if (armed && forwarded && !released) {
          frames.push({ direction: "received", bytes: message.length });
          incoming.push(receive);
          answered.resolve();
        } else receive();
      });
      server.onClose((code, reason) => socket.close({ code, reason }));
      socket.onClose((code, reason) => server.close({ code, reason }));
    });
  }
  return {
    arrived: first.promise,
    answered: answered.promise,
    frames,
    request: () => httpRequest,
    response: () => ({ status: httpStatus, body: httpAnswer }),
    arm() {
      armed = true;
    },
    forward() {
      forwarded = true;
      http?.release();
      for (const send of outgoing.splice(0)) send();
    },
    release() {
      released = true;
      answerGate.resolve();
      for (const receive of incoming.splice(0)) receive();
    },
    async dispose() {
      forwarded = true;
      released = true;
      armed = false;
      answerGate.resolve();
      for (const send of outgoing.splice(0)) send();
      for (const receive of incoming.splice(0)) receive();
      await http?.dispose();
    },
  };
}

export const ne01KeyboardEntry: Scenario = async (page, source) => {
  const { fixture, editor } = await setup(page, source);
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  await row(page, editor.target.id).focus();
  const places = await rowPlaces(page);
  const scroll = await page.evaluate(() => ({ x: scrollX, y: scrollY }));
  await openEditor(page, editor.target.id);
  await keepPlaces(
    page,
    places.filter((place) => place.id !== editor.target.id)
  );
  expect(await page.evaluate(() => ({ x: scrollX, y: scrollY }))).toEqual(scroll);
  await expect(
    page.locator("[data-staged-document], [data-node-editor] [data-document]")
  ).toHaveCount(0);
};
export const ne01: Scenario = ne01KeyboardEntry;

export const ne02ReadCompletes: Scenario = async (page, source) => {
  const { fixture, editor } = await setup(page, source);
  const expected = await readProperty(source, editor.content);
  const revision = await readProperty(source, editor.revision);
  const before = await neighbors(source, editor);
  const held = await holdRequest(page, `**${editor.content.path}`);
  const write = await heldWrite(page, editor);
  try {
    await openView(page, fixture, "graph");
    await row(page, editor.target.id).press("Enter");
    await held.arrived;
    await expect(editable(page)).toHaveCount(0);
    held.release();
    const box = editable(page);
    await expect(box).toHaveCount(1);
    expect(await editorContent(box)).toEqual(expected);
    for (const neighbor of editor.neighbors) {
      await expect(box).not.toContainText(neighbor.node.words);
    }
    await expect(page.locator('[contenteditable="true"]')).toHaveCount(1);
    await box.press("ControlOrMeta+Home");
    expect(await caret(box)).toBe(0);
    await box.press("ControlOrMeta+End");
    expect(await caret(box)).toBeGreaterThan(0);
    const outer = await page.evaluate(() => scrollY);
    await box.evaluate((element) => {
      element.scrollTop = element.scrollHeight;
    });
    expect(await page.evaluate(() => scrollY)).toBe(outer);
    write.arm();
    await box.pressSequentially(" Amber canonical revision.");
    const sent = await write.arrived;
    if (editor.transport.kind === "http") {
      if (!sent) throw new Error("HTTP native save has no request");
      expect(
        sent.headers()[editor.transport.revisionHeader.toLowerCase()]?.replaceAll('"', "")
      ).toBe(String(revision).replaceAll('"', ""));
    }
    write.forward();
    await write.answered;
    write.release();
    await expect(status(page)).toHaveText(/Saved/i);
    expect(await readProperty(source, editor.revision)).not.toEqual(revision);
    expect(await neighbors(source, editor)).toEqual(before);
    await expect(root(page)).not.toContainText(/revision conflict/i);
  } finally {
    await held.dispose();
    await write.dispose();
  }
};
export const ne02: Scenario = ne02ReadCompletes;

export const ne03PointerCaretBoundaries: Scenario = async (page, source) => {
  const { fixture, editor } = await setup(page, source);
  for (const edge of ["words", "before", "after"] as const) {
    await openView(page, fixture, "graph");
    const target = row(page, editor.target.id);
    const point =
      edge === "words"
        ? await words(target).evaluate((element) => {
            const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
            const text = walker.nextNode();
            if (!text || (text.textContent?.length ?? 0) < 6)
              throw new Error("caret fixture is too short");
            const range = document.createRange();
            range.setStart(text, 5);
            range.setEnd(text, 6);
            const rect = range.getBoundingClientRect();
            return { x: rect.left + 1, y: rect.top + rect.height / 2, offset: 5 };
          })
        : await target.locator(editor.atom.selector).evaluate(
            (element, args) => {
              const rect = element.getBoundingClientRect();
              return {
                x: args.edge === "before" ? rect.left - 1 : rect.right + 1,
                y: rect.top + rect.height / 2,
                offset: args.offset,
              };
            },
            { edge, offset: edge === "before" ? editor.atom.before : editor.atom.after }
          );
    if (source.surface.hasTouch) await page.touchscreen.tap(point.x, point.y);
    else await page.mouse.click(point.x, point.y);
    const box = editable(page);
    await expect(box).toHaveCount(1);
    await expect(page.locator('[contenteditable="true"]')).toHaveCount(1);
    await expect(target.locator('[contenteditable="true"]')).toHaveCount(1);
    await expect.poll(() => caret(box)).toBe(point.offset);
    await page.keyboard.press("Escape");
  }
};
export const ne03: Scenario = ne03PointerCaretBoundaries;

async function save(page: Page, source: ScenarioSource, observePending: boolean) {
  const { fixture, editor } = await setup(page, source);
  const write = await heldWrite(page, editor);
  try {
    await openView(page, fixture, "graph");
    const box = await openEditor(page, editor.target.id);
    const before = await neighbors(source, editor);
    const revision = await readProperty(source, editor.revision);
    const text = " Birch acknowledged node words.";
    write.arm();
    await box.press("ControlOrMeta+End");
    await box.pressSequentially(text);
    await write.arrived;
    await expect(box).toContainText(text.trim());
    await expect(status(page)).toContainText(/pending|saving/i);
    await expect(status(page)).not.toContainText(/Saved/i);
    write.forward();
    await write.answered;
    if (observePending) {
      // The server has answered; the browser still has no acknowledgment to call Saved.
      await expect(status(page)).toContainText(/pending|saving/i);
      await expect(status(page)).not.toContainText(/Saved/i);
      await expect(box).toContainText(text.trim());
    }
    write.release();
    await expect(status(page)).toHaveText(/Saved/i);
    await expect(status(page)).not.toContainText(/pending|saving/i);
    const persisted = await readProperty(source, editor.revision);
    expect(persisted).not.toEqual(revision);
    await expect(page.locator("[data-node-editor]")).toHaveAttribute(
      "data-persisted-revision",
      String(persisted)
    );
    expect(JSON.stringify(await readProperty(source, editor.content))).toContain(text.trim());
    expect(await neighbors(source, editor)).toEqual(before);
    await source.record("native-node-acknowledgment", {
      transport: editor.transport,
      response: write.response(),
      frames: write.frames,
      readRevision: revision,
      persistedRevision: persisted,
    });
    await page.reload();
    await expect(row(page, editor.target.id)).toContainText(text.trim());
    expect(await neighbors(source, editor)).toEqual(before);
  } finally {
    await write.dispose();
  }
}

export const ne04AcknowledgedSave: Scenario = (page, source) => save(page, source, false);
export const ne04: Scenario = ne04AcknowledgedSave;
export const ne11LocalToPending: Scenario = (page, source) => save(page, source, true);
export const ne11: Scenario = ne11LocalToPending;

export const ne05TwoClientAndUndo: Scenario = async (page, source) => {
  const { fixture, editor } = await setup(page, source);
  const browser = page.context().browser();
  if (!browser) throw new Error("live node text proof requires a second browser context");
  const context = await browser.newContext({
    baseURL: baseUrl,
    viewport: { width: source.surface.width, height: source.surface.height },
    hasTouch: source.surface.hasTouch,
    isMobile: source.surface.hasTouch,
  });
  try {
    await signIn(context, "bob");
    await withIssuePage(context, "bob");
    const other = await context.newPage();
    await openView(page, fixture, "graph");
    await openView(other, fixture, "graph");
    const own = await openEditor(page, editor.target.id);
    const remote = await openEditor(other, editor.target.id);
    await own.press("ControlOrMeta+End");
    await own.pressSequentially(" Cedar own edit.");
    await expect(remote).toContainText("Cedar own edit.");
    await remote.press("ControlOrMeta+Home");
    await remote.pressSequentially("Dune remote edit. ");
    await expect(own).toContainText("Dune remote edit.");
    await own.press("ControlOrMeta+z");
    for (const box of [own, remote]) {
      await expect(box).not.toContainText("Cedar own edit.");
      await expect(box).toContainText("Dune remote edit.");
    }
    await expect
      .poll(async () => JSON.stringify(await readProperty(source, editor.content)))
      .toContain("Dune remote edit.");
    expect(JSON.stringify(await readProperty(source, editor.content))).not.toContain(
      "Cedar own edit."
    );
  } finally {
    await context.close();
  }
};
export const ne05: Scenario = ne05TwoClientAndUndo;

async function refusedSave(page: Page, source: ScenarioSource, conflict: boolean) {
  const { fixture, editor } = await setup(page, source);
  const write = await heldWrite(page, editor);
  try {
    await openView(page, fixture, "graph");
    const box = await openEditor(page, editor.target.id);
    const before = await neighbors(source, editor);
    write.arm();
    await box.press("ControlOrMeta+End");
    await box.pressSequentially(" Elm local words stay.");
    await write.arrived;
    const preparation = conflict ? editor.conflict : editor.refuseSave;
    await source.request(preparation.method, preparation.path, preparation.body);
    write.forward();
    await write.answered;
    write.release();
    await expect(box).toContainText("Elm local words stay.");
    const reason = page
      .locator('[data-node-editor] [role="alert"], [data-node-editor] [role="status"]')
      .filter({ hasText: conflict ? editor.conflictReason : editor.saveReason });
    await expect(reason).toBeVisible();
    await expect(status(page)).not.toContainText(/Saved/i);
    expect(JSON.stringify(await readProperty(source, editor.content))).not.toContain(
      "Elm local words stay."
    );
    if (conflict) {
      await expect(
        page.locator("[data-node-editor]").getByRole("button", {
          name: editor.conflictAction,
          exact: true,
        })
      ).toBeVisible();
    }
    const answer = write.response();
    if (answer.status !== undefined) {
      expect(answer.status).toBeGreaterThanOrEqual(400);
      expect(answer.status).toBeLessThan(500);
      const body = answer.body as { error: string };
      await expect(reason).toContainText(body.error);
    }
    expect(await neighbors(source, editor)).toEqual(before);
    await source.record(conflict ? "node-revision-conflict" : "node-save-refusal", answer);
  } finally {
    await write.dispose();
  }
}

export const ne06SaveRefused: Scenario = (page, source) => refusedSave(page, source, false);
export const ne06RevisionConflict: Scenario = (page, source) => refusedSave(page, source, true);
export const ne06: Scenario = ne06SaveRefused;

export const ne07: Scenario = async (page, source) => {
  const { fixture, editor } = await setup(page, source);
  const writes = watchRequests(
    page,
    (request, url) =>
      !["GET", "HEAD"].includes(request.method()) &&
      /\/(nodes|operations|edits|text)(\/|$)/.test(url.pathname)
  );
  await openView(page, fixture, "graph");
  const before = await neighbors(source, editor);
  for (const node of [editor.readOnly, editor.protected]) {
    const target = row(page, node.id);
    await expect(target).toHaveCount(1);
    await target.press("Enter");
    await expect(editable(page)).toHaveCount(0);
    await press(source, words(target));
    await expect(target).toContainText(/read.only|protected|cannot edit/i);
    await expect(editable(page)).toHaveCount(0);
  }
  expect(writes).toHaveLength(0);
  expect(await neighbors(source, editor)).toEqual(before);
};

export const ne08EscapeToRow: Scenario = async (page, source) => {
  const { fixture, editor } = await setup(page, source);
  await openView(page, fixture, "graph");
  await press(source, row(page, editor.target.id).getByRole("button", { name: /zoom/i }));
  const breadcrumbs = root(page).locator('[aria-label="Breadcrumb"], [data-zoom-breadcrumbs]');
  await expect(breadcrumbs).toBeVisible();
  const url = page.url();
  await openEditor(page, editor.target.id);
  await page.keyboard.press("Escape");
  await expect(editable(page)).toHaveCount(0);
  await onScreen(page, row(page, editor.target.id));
  await expect(breadcrumbs).toBeVisible();
  expect(page.url()).toBe(url);
  await expect(page.getByRole("menu")).toHaveCount(0);
  await page.keyboard.press("m");
  await expect(page.getByRole("menu")).toBeVisible();
};
export const ne08: Scenario = ne08EscapeToRow;

export const ne09: Scenario = async (page, source) => {
  const { fixture, editor } = await setup(page, source);
  const write = await heldWrite(page, editor);
  try {
    await openView(page, fixture, "graph");
    const box = await openEditor(page, editor.target.id);
    const revision = await readProperty(source, editor.revision);
    write.arm();
    await box.dispatchEvent("compositionstart", { data: "" });
    await box.dispatchEvent("compositionupdate", { data: "あ" });
    await box.dispatchEvent("keydown", {
      key: "Enter",
      code: "Enter",
      isComposing: true,
      keyCode: 229,
    });
    await expect(box).toHaveCount(1);
    expect(await readProperty(source, editor.revision)).toEqual(revision);
    expect(write.request()).toBeUndefined();
    expect(write.frames).toHaveLength(0);
    await box.dispatchEvent("compositionend", { data: "あ" });
    await expect(box).toBeFocused();
  } finally {
    await write.dispose();
  }
};

export const ne10OpenRefused: Scenario = async (page, source) => {
  const { fixture, editor } = await setup(page, source);
  await openView(page, fixture, "graph");
  const target = row(page, editor.refusedRead.node.id);
  await expect(target).toContainText(editor.refusedRead.node.words);
  await target.focus();
  const places = await rowPlaces(page);
  const scroll = await page.evaluate(() => scrollY);
  const writes = watchRequests(
    page,
    (request, url) =>
      !["GET", "HEAD"].includes(request.method()) &&
      /\/(nodes|operations|edits|text)(\/|$)/.test(url.pathname)
  );
  const refused = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === editor.refusedRead.path &&
      response.request().method() === "GET"
  );
  await target.press("Enter");
  const response = await refused;
  expect(response.status()).toBe(editor.refusedRead.status);
  await expect(target).toContainText(editor.refusedRead.reason);
  await expect(words(target)).toContainText(editor.refusedRead.node.words);
  await expect(page.locator('[contenteditable="true"], [data-staged-document]')).toHaveCount(0);
  await keepPlaces(page, places);
  expect(await page.evaluate(() => scrollY)).toBe(scroll);
  expect(writes).toHaveLength(0);
  const reads = watchRequests(
    page,
    (request, url) =>
      request.method() === "GET" && /\/(text|head|snapshot)(\/|$)/.test(url.pathname)
  );
  await source.request(
    editor.authorizeRead.method,
    editor.authorizeRead.path,
    editor.authorizeRead.body
  );
  await openEditor(page, editor.refusedRead.node.id);
  expect(reads.length).toBeGreaterThan(0);
  expect(
    reads.every((request) => new URL(request.url()).pathname === editor.refusedRead.path)
  ).toBe(true);
};
export const ne10: Scenario = ne10OpenRefused;

const PENDING =
  "pending capability row 3 (real node-mode owner, text read, write and live transport)";

export const nodeEditorCases: readonly ScenarioCase[] = [
  { id: "NE-01", run: ne01, base: PENDING },
  { id: "NE-01", state: "node-edit/keyboard-entry", run: ne01KeyboardEntry, base: PENDING },
  { id: "NE-02", run: ne02, base: PENDING },
  { id: "NE-02", state: "node-edit/read-completes", run: ne02ReadCompletes, base: PENDING },
  { id: "NE-03", run: ne03, base: PENDING },
  {
    id: "NE-03",
    state: "node-edit/pointer-caret-boundaries",
    run: ne03PointerCaretBoundaries,
    base: PENDING,
  },
  { id: "NE-04", run: ne04, base: PENDING },
  { id: "NE-04", state: "node-edit/acknowledged-save", run: ne04AcknowledgedSave, base: PENDING },
  { id: "NE-05", run: ne05, base: PENDING },
  { id: "NE-05", state: "node-edit/two-client-and-undo", run: ne05TwoClientAndUndo, base: PENDING },
  { id: "NE-06", run: ne06, base: PENDING },
  { id: "NE-06", state: "node-edit/save-refused", run: ne06SaveRefused, base: PENDING },
  { id: "NE-06", state: "node-edit/revision-conflict", run: ne06RevisionConflict, base: PENDING },
  { id: "NE-07", run: ne07, base: PENDING },
  { id: "NE-08", run: ne08, base: PENDING },
  { id: "NE-08", state: "node-edit/escape-to-row", run: ne08EscapeToRow, base: PENDING },
  { id: "NE-09", run: ne09, base: PENDING },
  { id: "NE-10", run: ne10, base: PENDING },
  { id: "NE-10", state: "node-edit/open-refused", run: ne10OpenRefused, base: PENDING },
  { id: "NE-11", run: ne11, base: PENDING },
  { id: "NE-11", state: "node-edit/local-to-pending", run: ne11LocalToPending, base: PENDING },
];
