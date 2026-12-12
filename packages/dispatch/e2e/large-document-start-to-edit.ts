import { type BrowserContext, expect, type Page } from "@playwright/test";

// The start-to-edit page runs at the setting's CPU slowdown from before its navigation: this is
// its time from the navigation to the figure, and again from its Backspace to the server.
export const START_TO_EDIT_TIMEOUT_MS = 180_000;
/** The key the start-to-edit page presses the moment the editor takes edits. */
const START_KEY = "a";

declare global {
  interface Window {
    __largeDocumentStart: {
      focusWhenEditable: (timeoutMs: number) => Promise<void>;
      shown: (timeoutMs: number) => Promise<number>;
      restored: () => boolean;
    };
  }
}

/** The document the start-to-edit page opens, and how long each of its waits may take. */
type StartToEditPage = {
  /** The issue whose spec the page opens. */
  key: string;
  /** The editor the page waits for and types in. */
  selector: string;
  /** The server's canonical markdown of that spec, in a form the row's output may carry: a failed
   *  wait for it prints two of its readings. */
  storedText: () => Promise<string>;
  /** The timeout of each step of a wait that begins at `from`, a `performance.now()` reading,
   *  answered as the step begins. */
  wait: (from: number) => () => number;
};

/** The start-to-edit figure, on a page of its own in the measured reader's context (Alice, at the
 *  setting's viewport) that runs at `rate` from before its navigation; the measured reader's own
 *  open runs at none. From the navigation's commit the page waits for the editor to take edits and
 *  for nothing else, presses `START_KEY` the moment it does, and answers the figure
 *  (`installStartToEdit`). Backspace then takes the key out again, and the page closes once the
 *  server answers the document's text from before the key, so that the measured reader opens the
 *  document as it was. It never waits for the drawn document. The wait for the figure begins at
 *  the navigation, and the Backspace's wait for the server at the Backspace. A line gives the
 *  figure, the Backspace's time to the server and the page's whole time, from its `newPage` to
 *  its close, in numbers. */
export async function measureStartToEdit(
  context: BrowserContext,
  rate: number,
  label: string,
  { key, selector, storedText, wait }: StartToEditPage
): Promise<number> {
  const before = await storedText();
  const opened = performance.now();
  const page = await context.newPage();
  let figure: number;
  let serverBack: number;
  try {
    await installStartToEdit(page, selector, START_KEY);
    const cpu = await context.newCDPSession(page);
    try {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate });
      const toFigure = wait(performance.now());
      await page.goto(`/issues/${key}/spec`, { waitUntil: "commit", timeout: toFigure() });
      await page.evaluate((ms) => window.__largeDocumentStart.focusWhenEditable(ms), toFigure());
      await page.keyboard.press(START_KEY);
      figure = await page.evaluate((ms) => window.__largeDocumentStart.shown(ms), toFigure());
      const backspaced = performance.now();
      const toServer = wait(backspaced);
      await page.keyboard.press("Backspace");
      await page.waitForFunction(() => window.__largeDocumentStart.restored(), undefined, {
        timeout: toServer(),
      });
      // The page's edits reach the room on the socket's own time, so the server's canonical
      // markdown is read until it is the text from before the key again, and only then the
      // page closes: the Backspace has reached the room, and no key is left in the document.
      await expect
        .poll(storedText, {
          intervals: [250, 500, 1_000],
          message: "the server holds the document's text from before the start key",
          timeout: toServer(),
        })
        .toBe(before);
      serverBack = performance.now() - backspaced;
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
  } finally {
    await page.close();
  }
  console.log(
    `large document start-to-edit page (${label}): figure ${figure.toFixed(1)} ms, server back to its text ${serverBack.toFixed(1)} ms, page ${(performance.now() - opened).toFixed(1)} ms in all`
  );
  return figure;
}

/** The page side of the start-to-edit figure (`measureStartToEdit`). `focusWhenEditable` focuses
 *  the editor `selector` names the moment it carries `contenteditable="true"`, and the first
 *  trusted keydown of `key` in it starts a check on each animation frame for the caret collapsed in
 *  a text node just after `key`, where the keydown did not have it. The figure is
 *  `performance.now()` once that frame has painted, read as `afterPaint` of `installMeasurement`
 *  (`e2e/large-document-cost.e2e.ts`) reads a paint, so it counts from the start of the
 *  document's own navigation. */
function installStartToEdit(page: Page, selector: string, key: string) {
  return page.addInitScript(
    ({ selector, key }) => {
      let editor: HTMLElement | undefined;
      let atKeydown: { node: Node | null; offset: number } | undefined;
      let typed: { node: Text; offset: number } | undefined;
      let untyped: { index: number; text: string } | undefined;
      const figure = Promise.withResolvers<number>();

      // A message posted in the animation frame that showed the key arrives once that frame has
      // painted. Only then does the page read what Backspace must bring back.
      const channel = new MessageChannel();
      channel.port1.onmessage = () => {
        const painted = performance.now();
        if (editor && typed) {
          let block: Node = typed.node;
          while (block.parentNode && block.parentNode !== editor) block = block.parentNode;
          const upToCaret = document.createRange();
          upToCaret.setStart(block, 0);
          upToCaret.setEnd(typed.node, typed.offset);
          const at = upToCaret.toString().length;
          const text = block.textContent ?? "";
          untyped = {
            index: Array.prototype.indexOf.call(editor.children, block),
            text: text.slice(0, at - 1) + text.slice(at),
          };
        }
        figure.resolve(painted);
      };

      /** The caret where it stands collapsed in a text node of the editor just after `key`, and
       *  somewhere other than at the keydown; undefined anywhere else. */
      function caretAfterKey() {
        const selection = getSelection();
        const node = selection?.focusNode;
        const offset = selection?.focusOffset ?? 0;
        if (!editor || !selection?.isCollapsed || !(node instanceof Text) || !editor.contains(node))
          return undefined;
        if (offset === 0 || node.data[offset - 1] !== key) return undefined;
        if (node === atKeydown?.node && offset === atKeydown.offset) return undefined;
        return { node, offset };
      }

      function eachFrame() {
        typed = caretAfterKey();
        if (typed) channel.port2.postMessage(undefined);
        else requestAnimationFrame(eachFrame);
      }

      document.addEventListener(
        "keydown",
        (event) => {
          if (
            atKeydown ||
            !editor ||
            !event.isTrusted ||
            event.key !== key ||
            !(event.target instanceof Node) ||
            !editor.contains(event.target)
          )
            return;
          const selection = getSelection();
          atKeydown = { node: selection?.focusNode ?? null, offset: selection?.focusOffset ?? 0 };
          requestAnimationFrame(eachFrame);
        },
        { capture: true }
      );

      window.__largeDocumentStart = {
        focusWhenEditable(timeoutMs) {
          const { promise, resolve, reject } = Promise.withResolvers<void>();
          // Read on attribute changes alone: a walk of the page on each frame would slow the open.
          const observer = new MutationObserver(take);
          const timer = setTimeout(() => {
            observer.disconnect();
            reject(new Error(`the editor took no edits in ${timeoutMs} ms`));
          }, timeoutMs);
          function take() {
            const live = document.querySelector(selector);
            if (!(live instanceof HTMLElement) || live.getAttribute("contenteditable") !== "true")
              return;
            observer.disconnect();
            clearTimeout(timer);
            editor = live;
            // In a task of its own, where a reader's click on the first blocks drawn would land.
            setTimeout(() => {
              live.focus();
              resolve();
            }, 0);
          }
          observer.observe(document, {
            attributeFilter: ["contenteditable", "data-write-path"],
            attributes: true,
            subtree: true,
          });
          take();
          return promise;
        },
        shown(timeoutMs) {
          const { promise, reject } = Promise.withResolvers<never>();
          const timer = setTimeout(
            () => reject(new Error(`no frame showed ${key} in ${timeoutMs} ms`)),
            timeoutMs
          );
          return Promise.race([figure.promise, promise]).finally(() => clearTimeout(timer));
        },
        restored: () =>
          !!untyped && editor?.children.item(untyped.index)?.textContent === untyped.text,
      };
    },
    { selector, key }
  );
}
