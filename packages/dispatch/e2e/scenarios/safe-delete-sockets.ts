import { FRAGMENT_NAME } from "@legion/proof-editor/roots";
import { Y } from "@legion/proof-editor/sync-wire";
import type { Page } from "@playwright/test";
import { documentFrame } from "../document-frames";
import { versionReceipt } from "../tools/raw-document-socket";

export function rawEndpoint(origin: string, id: string): URL {
  const address = new URL(`/ws/doc/${id}`, origin);
  address.protocol = address.protocol === "https:" ? "wss:" : "ws:";
  return address;
}

export function earlierUpdate(marker: string): Uint8Array {
  const doc = new Y.Doc();
  try {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.setAttribute("blockId", crypto.randomUUID());
    paragraph.insert(0, [new Y.XmlText(marker)]);
    doc.getXmlFragment(FRAGMENT_NAME).push([paragraph]);
    return Y.encodeStateAsUpdate(doc);
  } finally {
    doc.destroy();
  }
}

export function textInUpdate(update: Uint8Array): string {
  return Y.decodeUpdate(update)
    .structs.flatMap((item) =>
      item instanceof Y.Item && item.content instanceof Y.ContentString ? [item.content.str] : []
    )
    .join("");
}

export function trackWrites(page: Page, id: string) {
  const receipts: { text: string; status: number }[] = [];
  const writeReceipts: string[] = [];
  const addresses: URL[] = [];
  page.on("websocket", (socket) => {
    const address = new URL(socket.url());
    if (address.pathname !== `/ws/doc/${id}`) return;
    addresses.push(address);
    const replies: string[] = [];
    socket.on("framesent", ({ payload }) => {
      const frame = documentFrame(payload, "page", 0, 0);
      if (frame.update !== undefined) replies.push(textInUpdate(frame.update));
    });
    socket.on("framereceived", ({ payload }) => {
      const frame = documentFrame(payload, "server", 0, 0);
      if (frame.document !== id) return;
      const version = versionReceipt(frame.stateless);
      if (version !== undefined) writeReceipts.push(version);
      const { status } = frame;
      if (status === undefined) return;
      const text = replies.shift();
      if (text !== undefined) receipts.push({ text, status });
    });
  });
  return {
    addresses,
    writeReceipts,
    receipt(marker: string): boolean {
      return receipts.some(({ text, status }) => status === 1 && text.includes(marker));
    },
  };
}

export async function isolateSecondPage(page: Page, origin: string, id: string) {
  let isolated = false;
  await page.route(
    (url) => url.origin === origin,
    (route) => (isolated ? route.abort("internetdisconnected") : route.continue())
  );
  await page.addInitScript((artifactId) => {
    let offline = false;
    const Native = window.WebSocket;
    const deferredClose: (() => void)[] = [];
    const delivered = new WeakSet<CloseEvent>();
    const closed: number[] = [];
    const isDocument = (url: string) =>
      new URL(url, location.href).pathname === `/ws/doc/${artifactId}`;
    window.addEventListener("dispatch-check-offline", () => {
      offline = true;
    });
    window.addEventListener("dispatch-check-online", () => {
      offline = false;
      for (const deliver of deferredClose.splice(0)) deliver();
    });
    window.addEventListener("dispatch-check-close-codes", (event) => {
      (event as CustomEvent<(codes: number[]) => void>).detail(closed.slice());
    });
    window.WebSocket = class extends Native {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        this.addEventListener("message", (event) => {
          if (offline) event.stopImmediatePropagation();
        });
        if (isDocument(String(url)))
          this.addEventListener("close", (event) => {
            // The browser route can relay a real wire close as a script-created event.
            if (delivered.has(event)) return;
            closed.push(event.code);
            if (!offline) return;
            event.stopImmediatePropagation();
            deferredClose.push(() => {
              delivered.add(event);
              this.dispatchEvent(event);
            });
          });
      }
      override send(data: Parameters<WebSocket["send"]>[0]): void {
        if (!offline) super.send(data);
      }
    };
  }, id);
  return {
    async offline(): Promise<void> {
      isolated = true;
      await page.evaluate(() => window.dispatchEvent(new Event("dispatch-check-offline")));
    },
    async online(): Promise<void> {
      isolated = false;
      await page.evaluate(() => window.dispatchEvent(new Event("dispatch-check-online")));
    },
    closes: () =>
      page.evaluate(() => {
        let closed: number[] = [];
        window.dispatchEvent(
          new CustomEvent("dispatch-check-close-codes", {
            detail: (codes: number[]) => {
              closed = codes;
            },
          })
        );
        return closed;
      }),
  };
}
