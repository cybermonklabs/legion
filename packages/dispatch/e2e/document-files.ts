import { documentEditor } from "./editor";
import type { Refusal } from "./sends";
import { expect, type Locator, type Page } from "./test";

export interface DocumentFile {
  readonly base64: string;
  readonly name: string;
  readonly mimeType: string;
}

type Point = { readonly x: number; readonly y: number };

export function pasteFiles(
  target: Locator,
  files: readonly DocumentFile[],
  { html }: { html?: string } = {}
): Promise<void> {
  return handFiles(target, files, { kind: "paste", html });
}

/** Coordinates in the viewport of the gap at `offset` in a seeded paragraph's text. */
export async function pointInText(paragraph: Locator, offset: number): Promise<Point> {
  await paragraph.scrollIntoViewIfNeeded();
  return paragraph.evaluate((node, offset) => {
    const text = node.firstChild;
    if (!(text instanceof Text)) throw new Error("Expected a paragraph starting with text");
    const range = node.ownerDocument.createRange();
    range.setStart(text, offset);
    range.collapse(true);
    const { x, y, height } = range.getBoundingClientRect();
    return { x, y: y + height / 2 };
  }, offset);
}

export function dropFilesAt(
  page: Page,
  point: Point,
  files: readonly DocumentFile[]
): Promise<void> {
  return handFiles(documentEditor(page), files, { kind: "drop", point });
}

async function handFiles(
  target: Locator,
  files: readonly DocumentFile[],
  event: { kind: "paste"; html?: string } | { kind: "drop"; point: Point }
): Promise<void> {
  await target.evaluate(
    (node, { event, files }) => {
      const data = new DataTransfer();
      for (const { base64, mimeType, name } of files) {
        const bytes = Uint8Array.from(atob(base64), (char) => char.charCodeAt(0));
        data.items.add(new File([bytes], name, { type: mimeType }));
      }
      if (event.kind === "paste") {
        if (event.html !== undefined) data.setData("text/html", event.html);
        // As in sends.ts, give the event the DataTransfer explicitly for browsers that ignore
        // the clipboardData initializer of a programmatic ClipboardEvent.
        const paste = new Event("paste", { bubbles: true, cancelable: true });
        Object.defineProperty(paste, "clipboardData", { value: data });
        node.dispatchEvent(paste);
      } else {
        node.dispatchEvent(
          new DragEvent("drop", {
            bubbles: true,
            cancelable: true,
            clientX: event.point.x,
            clientY: event.point.y,
            dataTransfer: data,
          })
        );
      }
    },
    { event, files }
  );
}

type UploadAnswer = "pass" | "abort" | "lose answer" | Refusal;

/** Hold each upload POST until its release. After a lost answer, leave all retries unheld. */
export async function holdUploads(page: Page, path: string) {
  const attempts: { key: string | null; release: (answer: UploadAnswer) => void }[] = [];
  let passLater = false;
  await page.route(`**${path}`, async (route) => {
    const request = route.request();
    if (request.method() !== "POST") return route.fallback();
    const gate = Promise.withResolvers<UploadAnswer>();
    // The next action in the row starts only after the request and its key are both recorded.
    attempts.push({ key: await request.headerValue("idempotency-key"), release: gate.resolve });
    const answer = passLater ? "pass" : await gate.promise;
    if (answer === "pass") return route.fallback();
    if (answer === "abort") return route.abort();
    if (answer === "lose answer") {
      passLater = true;
      const response = await route.fetch();
      try {
        expect(response.status(), "the server stored the upload before its answer was lost").toBe(
          201
        );
      } finally {
        await response.dispose();
        await route.abort();
      }
      return;
    }
    return route.fulfill({
      status: answer.status,
      json: { code: answer.code, error: answer.error },
    });
  });
  return {
    keys: () => attempts.map(({ key }) => key),
    posts: () => attempts.length,
    release(attempt: number, answer: UploadAnswer = "pass") {
      const held = attempts[attempt - 1];
      if (held === undefined) throw new Error(`Upload attempt ${attempt} has not arrived`);
      held.release(answer);
    },
  };
}
