import { dirname, join } from "node:path";
import { baseUrl } from "./api";
import { onA, setHandshake, waitForReading } from "./cross-build-document-admission";
import {
  documentTextRequest,
  expectDocumentScope,
  measuredLoad,
  note,
  predictDocumentScope,
  readProcessCommit,
  savedEditDocuments,
  splitContext,
  unknown,
} from "./cross-build-test-helpers";
import { connectedDot, documentEditor } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { binaryB, type DispatchProcess, entryChunkOf, webDistOf } from "./harness-processes";
import type { SavedEditDocument } from "./kept-edits";
import { documentSockets } from "./proxy-client";
import {
  deleteWrittenDocument,
  restoreWrittenDocument,
  setDocumentDeleteFlag,
} from "./safe-delete";
import { releaseCommitAt } from "./schema-admission";
import { type Browser, expect, type Page, test } from "./test";
import { authenticationOutcome, watchDocumentSockets } from "./witness/doc-wire";

type PageClass = "earlier" | "current";

export async function openBuildBPage(
  page: Page,
  document: SavedEditDocument,
  server: DispatchProcess,
  expectedClass: PageClass,
  expectedPageCommit?: string
) {
  const binary = binaryB;
  if (binary === undefined) unknown("DISPATCH_E2E_BINARY_B is unset");
  const dist = webDistOf("b");
  const { entry, pageCommit, wantedServer } = (() => {
    try {
      return {
        entry: entryChunkOf(expectedClass === "current" ? join(dirname(binary), "web") : dist),
        pageCommit: releaseCommitAt(dirname(dist)),
        wantedServer:
          process.env.DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE ?? releaseCommitAt(dirname(binary)),
      };
    } catch (error) {
      return unknown(`cannot read the selected page and server builds: ${String(error)}`);
    }
  })();
  const serverCommit = await readProcessCommit("b").catch((error: unknown) =>
    unknown(`cannot read the supported Dispatch B release: ${String(error)}`)
  );
  if (serverCommit !== wantedServer) {
    unknown(`Dispatch B reports ${serverCommit}, expected supported release ${wantedServer}`);
  }
  if (pageCommit !== (expectedPageCommit ?? serverCommit)) {
    unknown(`the web bundle is ${pageCommit}, expected ${expectedPageCommit ?? serverCommit}`);
  }
  const prediction = await predictDocumentScope("b", server, document);
  const prior = new Set((await documentSockets(baseUrl, document.id)).map(({ id }) => id));
  const sockets = watchDocumentSockets(page, document.id);
  const textRequest = documentTextRequest(page, document);
  try {
    await measuredLoad(page, "b", server, () =>
      page.goto(document.path, { waitUntil: "domcontentloaded" })
    );
    const served = await page
      .locator('head > script[type="module"][src^="/assets/"]')
      .getAttribute("src", { timeout: expectTimeout });
    if (served !== entry) throw new Error(`observed entry ${served}, expected ${entry}`);
  } catch (error) {
    unknown(`could not prove the selected page's entry chunk: ${String(error)}`);
  }
  const request = await textRequest;
  if (request === undefined) unknown("the browser made no document text API request");
  const socket = await waitForReading(() => sockets[0], "the page opened no document socket");
  const upgrade = await waitForReading(
    async () =>
      (await documentSockets(baseUrl, document.id)).find(
        ({ id, open, upstream, path }) =>
          !prior.has(id) &&
          open &&
          upstream === server &&
          path === `${socket.url.pathname}${socket.url.search}`
      ),
    `no new proxied document upgrade on ${server}`
  );
  const httpCapability = await request.headerValue("Dispatch-Web-Capabilities");
  const httpBuild = await request.headerValue("Dispatch-Web-Build");
  const socketCapability = socket.url.searchParams.get("web_capabilities");
  const namesDelete = (value: string | null) =>
    value?.split(",").some((token) => token.trim() === "document-delete") === true;
  const pageClass: PageClass | "unknown" =
    namesDelete(httpCapability) && namesDelete(socketCapability)
      ? "current"
      : httpBuild !== null && httpCapability === null && socketCapability === null
        ? "earlier"
        : "unknown";
  const observed = () => authenticationOutcome(socket, document.id);
  const auth = await waitForReading(
    observed,
    `no authentication frame on ${server}`,
    expectTimeout
  );
  note(
    "B11 page wire",
    JSON.stringify({
      server,
      serverCommit,
      pageCommit,
      entry,
      httpCapability,
      socketCapability,
      pageClass,
      upgrade: 101,
      socketId: upgrade.id,
      authenticated: auth,
      computed: prediction.scope,
      inputs: prediction.reading,
    })
  );
  if (pageClass !== expectedClass) {
    unknown(`B11 expected ${expectedClass} page, observed ${pageClass} on ${server}`);
  }
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText(/^connected(?:$| · )/u);
  const scope = await expectDocumentScope(
    page,
    observed,
    prediction,
    undefined,
    "the socket gets its expected scope"
  );
  expect(socket.url.searchParams.get("schema_version")).toBe(
    String(prediction.reading.page.version)
  );
  expect(socket.url.searchParams.get("schema_creatable")).toBe(
    String(prediction.reading.page.creatable)
  );
  return { id: upgrade.id, scope };
}

async function pageCompatibility(browser: Browser, kind: PageClass, pageCommit?: string) {
  test.setTimeout(40_000);
  const [document] = await savedEditDocuments("Page capabilities across Dispatch builds", [
    "Page notes",
  ]);
  if (document === undefined) unknown("the page-capability fixture created no document");
  await setHandshake("passthrough");
  await setDocumentDeleteFlag("a", "on");
  try {
    const b = await splitContext(browser, "b", "b");
    try {
      await openBuildBPage(await b.newPage(), document, "b", kind, pageCommit);
    } finally {
      await b.close();
    }
    const a = await splitContext(browser, "b", "a");
    try {
      const { id } = await openBuildBPage(await a.newPage(), document, "a", kind, pageCommit);
      await deleteWrittenDocument(onA, document.id);
      const close = await waitForReading(
        async () =>
          (await documentSockets(baseUrl, document.id)).find((row) => row.id === id)?.closed,
        "the original Dispatch A document socket has no delete close",
        expectTimeout
      );
      note("B11 page delete", JSON.stringify({ server: "a", socketId: id, closeCode: close.code }));
      expect(close.code, "delete close on the original page socket").toBe(
        kind === "earlier" ? 4412 : 4410
      );
      await restoreWrittenDocument(onA, document.id);
    } finally {
      await a.close();
    }
  } finally {
    await setDocumentDeleteFlag("a", "off");
    await setHandshake("eager");
  }
}

export async function v44PageCompatibility({ browser }: { browser: Browser }) {
  await pageCompatibility(browser, "earlier", "d8e9c87e2c6ca5d54643a1ab2a618ea4155d249a");
}

export async function f0PageCompatibility({ browser }: { browser: Browser }) {
  await pageCompatibility(browser, "earlier", "281715fbc079c761e5693c66eb2d1224a2c099be");
}

export async function currentPageCompatibility({ browser }: { browser: Browser }) {
  await pageCompatibility(browser, "current");
}

export async function wrongPageClass({ browser }: { browser: Browser }) {
  await pageCompatibility(browser, "earlier");
}
