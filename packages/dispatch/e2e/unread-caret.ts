import { createIssue, createProject, getArtifactText } from "./api";
import { connectedDot, documentEditor } from "./editor";
import { settledValue } from "./settled";
import {
  type Browser,
  type BrowserContext,
  type devices,
  expect,
  type Locator,
  type Page,
} from "./test";
import { asUser } from "./users";

interface KeptTransaction {
  getMeta(key: string): unknown;
}

interface KeptMouseDown {
  readonly delayedSelectionSync: boolean;
  done: () => void;
}

interface KeptView {
  readonly state: {
    readonly selection: {
      readonly empty: boolean;
      readonly from: number;
      readonly head: number;
      readonly to: number;
    };
  };
  dispatch: (transaction: KeptTransaction) => void;
  readonly input: { readonly mouseDown: KeptMouseDown | null };
  posAtCoords(coords: { left: number; top: number }): { pos: number } | null;
  posAtDOM(node: Node, offset: number): number;
}

type RemoteDispatch = "caret redraw" | "remote change";

declare global {
  interface Window {
    __unreadCaretEditor?: Element;
    __unreadCaretView?: KeptView;
    __unreadCaretHold?: (event: Event) => void;
    __unreadCaretDispatches?: RemoteDispatch[];
  }
}

const THREE_PARAGRAPHS = ["abcdef", "abcdef", "abcdef"];

export async function freshDocument(): Promise<{ key: string; artifactId: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${THREE_PARAGRAPHS.join("\n\n")}\n`,
    title: "A caret moved before the editor read it",
  });
  return { artifactId: issue.primary_artifact_id, key: issue.key };
}

interface DevicePage {
  descriptor: (typeof devices)[string];
  vendor?: string;
}

export async function openAs(
  browser: Browser,
  login: string,
  key: string,
  device?: DevicePage
): Promise<{ context: BrowserContext; page: Page }> {
  let context: BrowserContext;
  if (device === undefined) {
    context = await asUser(browser, login);
  } else {
    const { defaultBrowserType: _engine, ...emulation } = device.descriptor;
    context = await asUser(browser, login, emulation);
    if (device.vendor !== undefined) {
      await context.addInitScript((reported) => {
        Object.defineProperty(Navigator.prototype, "vendor", { get: () => reported });
      }, device.vendor);
    }
  }
  const page = await context.newPage();
  await page.goto(`/issues/${key}/spec`);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(paragraph(page, 2)).toBeVisible();
  return { context, page };
}

export function paragraph(page: Page, number: number): Locator {
  return documentEditor(page)
    .locator("p")
    .nth(number - 1);
}

async function storedParagraphs(artifactId: string): Promise<string[]> {
  const { markdown } = await getArtifactText(artifactId);
  return markdown.replace(/\n$/, "").split("\n\n");
}

export function shownParagraphs(page: Page): Promise<string[]> {
  return documentEditor(page)
    .locator("p")
    .evaluateAll((elements) =>
      elements.map((element) => {
        let text = "";
        const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          if (node.parentElement?.isContentEditable === true) text += node.textContent ?? "";
        }
        return text;
      })
    );
}

export async function expectStored(
  page: Page,
  artifactId: string,
  expected: readonly string[]
): Promise<void> {
  const shown = await settledValue("the editor's paragraphs", () => shownParagraphs(page));
  await expect.poll(() => storedParagraphs(artifactId)).toEqual(shown);
  expect(shown, "the stored text").toEqual(expected);
}

export async function keepDocumentView(
  page: Page,
  editor: Locator = page.locator('[role="textbox"][aria-label="Document editor"]').first()
): Promise<void> {
  await editor.evaluate((element) => {
    window.__unreadCaretEditor = element;
  });
  const cdp = await page.context().newCDPSession(page);
  try {
    const { result } = await cdp.send("Runtime.evaluate", {
      expression: "document",
      objectGroup: "unread-caret",
    });
    if (result.objectId === undefined) throw new Error("the page answered no document object");
    const { listeners } = await cdp.send("DOMDebugger.getEventListeners", {
      objectId: result.objectId,
    });
    for (const { originalHandler, type } of listeners) {
      if (type !== "selectionchange" || originalHandler?.objectId === undefined) continue;
      const { internalProperties } = await cdp.send("Runtime.getProperties", {
        objectId: originalHandler.objectId,
        ownProperties: true,
      });
      const bound = internalProperties?.find(({ name }) => name === "[[BoundThis]]")?.value;
      if (bound?.objectId === undefined) continue;
      const { result: kept } = await cdp.send("Runtime.callFunctionOn", {
        functionDeclaration: `function () {
          if (this.view === undefined || this.view.dom !== window.__unreadCaretEditor) return false;
          window.__unreadCaretView = this.view;
          return true;
        }`,
        objectId: bound.objectId,
        returnByValue: true,
      });
      if (kept.value === true) return;
    }
    throw new Error("no selectionchange listener of the page is the editor's");
  } finally {
    await cdp.detach();
  }
}

export function holdSelectionReads(page: Page): Promise<void> {
  return page.evaluate(() => {
    const hold = (event: Event) => event.stopImmediatePropagation();
    window.addEventListener("selectionchange", hold, { capture: true });
    window.__unreadCaretHold = hold;
  });
}

export function endSelectionHold(page: Page): Promise<void> {
  return page.evaluate(() => {
    const hold = window.__unreadCaretHold;
    if (hold === undefined) throw new Error("no selectionchange is held");
    window.removeEventListener("selectionchange", hold, { capture: true });
    window.__unreadCaretHold = undefined;
    document.dispatchEvent(new Event("selectionchange"));
  });
}

export const INPUTS_WITHOUT_A_KEY: Record<string, (page: Page, text: string) => Promise<void>> = {
  "an input method composes": async (page, text) => {
    const cdp = await page.context().newCDPSession(page);
    for (let end = 1; end <= text.length; end += 1) {
      await cdp.send("Input.imeSetComposition", {
        selectionEnd: end,
        selectionStart: end,
        text: text.slice(0, end),
      });
    }
    await cdp.send("Input.insertText", { text });
    await cdp.detach();
  },
  "comes with no key before it": (page, text) => page.keyboard.insertText(text),
};

export async function putInAfterAnUnreadClick(
  page: Page,
  target: Locator,
  put: () => Promise<void>
): Promise<void> {
  await keepDocumentView(page);
  await holdSelectionReads(page);
  await target.click();
  const { browser, proseMirror } = await readCarets(target);
  expect(browser, "the browser's caret is in the clicked paragraph").not.toBeNull();
  expect(proseMirror, "ProseMirror has not read the click").not.toBe(browser);
  await put();
  await endSelectionHold(page);
}

export function recordRemoteDispatches(page: Page): Promise<void> {
  return page.evaluate(() => {
    const view = window.__unreadCaretView;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    const record: RemoteDispatch[] = [];
    window.__unreadCaretDispatches = record;
    const dispatch = view.dispatch;
    view.dispatch = (transaction) => {
      if (transaction.getMeta("yjs-cursor$") !== undefined) record.push("caret redraw");
      const sync = transaction.getMeta("y-sync$");
      if (typeof sync === "object" && sync !== null && "isChangeOrigin" in sync) {
        if (sync.isChangeOrigin === true) record.push("remote change");
      }
      dispatch(transaction);
    };
  });
}

export function remoteDispatches(page: Page): Promise<RemoteDispatch[]> {
  return page.evaluate(() => {
    const record = window.__unreadCaretDispatches;
    if (record === undefined) throw new Error("no dispatches are recorded");
    return [...record];
  });
}

export interface Carets {
  browser: number | null;
  proseMirror: number;
}

export function readCarets(target: Locator): Promise<Carets> {
  return target.evaluate((element) => {
    const view = window.__unreadCaretView;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    const selection = window.getSelection();
    const focus = selection?.focusNode ?? null;
    let browser: number | null = null;
    if (selection?.isCollapsed === true && focus !== null && element.contains(focus)) {
      const point = document.createRange();
      point.setStart(focus, selection.focusOffset);
      browser = 0;
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
        if (text.parentElement?.isContentEditable !== true) continue;
        if (text === focus) {
          browser += selection.focusOffset;
          break;
        }
        if (point.comparePoint(text, text.textContent?.length ?? 0) > 0) break;
        browser += text.textContent?.length ?? 0;
      }
    }
    return { browser, proseMirror: view.state.selection.head - view.posAtDOM(element, 0) };
  });
}

export function labelAt(page: Page, number: number, name: string): Promise<number | null> {
  return paragraph(page, number).evaluate((element, name) => {
    const label = Array.from(element.querySelectorAll(".proof-collab-cursor__label")).find(
      (candidate) => candidate.textContent === name
    );
    const caret = label?.closest(".ProseMirror-yjs-cursor");
    if (caret == null) return null;
    let count = 0;
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
      if (text.parentElement?.isContentEditable !== true) continue;
      if (caret.compareDocumentPosition(text) & Node.DOCUMENT_POSITION_FOLLOWING) break;
      count += text.textContent?.length ?? 0;
    }
    return count;
  }, name);
}
