import { setTimeout as sleep } from "node:timers/promises";
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { baseUrl } from "./api";
import { ageEarlierPageReads, EARLIER_LIST_STALE_AGE_MS } from "./cross-build-delete-flag";
import {
  checkedStoredText,
  documentCloses,
  expectDocumentSocket,
  expectEarlierPage,
  expectNoDeleteCloses,
  expectTypingRefused,
  focusReturnedPage,
  inputControl,
  loadEarlierPage,
  onA,
  replaySwitches,
  requireEarlierBuild,
  requireV44ReplayControl,
  s1ReleaseCommit,
  seedCountZeroRow,
  tryReadOnlyInput,
  waitForReading,
  watchCapability,
  witnessOldReplay,
} from "./cross-build-document-admission";
import { openBuildBPage } from "./cross-build-page-capabilities";
import {
  builds,
  checkedStoredDocument,
  note,
  pinContext,
  pollReading,
  proxiedRequests,
  savedEditDocuments,
  socketsProxied,
  splitContext,
  unknown,
} from "./cross-build-test-helpers";
import { documentEditor, documentTransport, typeAtEnd } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { type HeldRequests, holdRequests } from "./held-press";
import { keptEditsPanel, type StoredEditRow, storedRows } from "./kept-edits";
import { documentSockets } from "./proxy-client";
import {
  deleteWrittenDocument,
  restoreWrittenDocument,
  setDocumentDeleteFlag,
  setSafeDeleteSwitches,
  setTestDocumentMark,
  storedText,
  withStoredDocument,
} from "./safe-delete";
import { type APIResponse, type Browser, expect, type Page, type Request, test } from "./test";
import { updateText, watchDocumentSockets } from "./witness/doc-wire";
import { documentText, documentTextWithUpdates } from "./witness/shadow";

interface Typed {
  readonly accepted: string;
  readonly pressed: number;
  readonly shown: string;
}

interface Typist {
  deleted(): void;
  stop(): Promise<Typed>;
}

async function typeSteadily(page: Page): Promise<Typist> {
  const input = await page.evaluateHandle(() => {
    let accepted = "";
    let shown = "";
    const take = (event: Event) => {
      if (
        !(event instanceof InputEvent) ||
        !event.isTrusted ||
        event.inputType !== "insertText" ||
        event.data === null ||
        !(event.target instanceof HTMLElement) ||
        !event.target.matches('[role="textbox"][aria-label="Document editor"]')
      ) {
        return;
      }
      accepted += event.data;
      shown = Array.from(event.target.querySelectorAll("p")).at(-1)?.textContent ?? "";
    };
    document.addEventListener("input", take, true);
    return () => {
      document.removeEventListener("input", take, true);
      return { accepted, shown };
    };
  });
  let pressed = 1;
  let deleted = false;
  let typing = true;
  const presses = (async () => {
    await typeAtEnd(page, "a");
    while (typing) {
      await sleep(10);
      if (!typing) break;
      const alphabet = deleted ? "0123456789" : "abcdefghijklmnopqrstuvwxyz";
      await page.keyboard.insertText(alphabet.charAt(pressed % alphabet.length));
      pressed += 1;
    }
  })();
  return {
    deleted() {
      deleted = true;
    },
    async stop() {
      typing = false;
      try {
        await presses;
        return { ...(await input.evaluate((read) => read())), pressed };
      } finally {
        await input.dispose();
      }
    },
  };
}

export async function originalEditor(page: Page): Promise<() => Promise<void>> {
  const editor = await documentEditor(page).elementHandle();
  let navigated = false;
  page.on("framenavigated", (frame) => {
    if (frame === page.mainFrame()) navigated = true;
  });
  return async () => {
    if (navigated || !(await editor.evaluate((node) => node.isConnected).catch(() => false))) {
      unknown("the earlier page did not keep its original editor through the restore");
    }
  };
}

async function inputThroughDelete(browser: Browser, capable: boolean): Promise<void> {
  test.setTimeout(40_000);
  requireEarlierBuild();
  const dual = !capable && inputControl === "replay";
  const s1Smoke = !capable && process.env.RELEASE_SMOKE_TAG_COMMIT === s1ReleaseCommit;
  if (dual) requireV44ReplayControl();
  const [document] = await savedEditDocuments(
    `${capable ? "A capable" : "An earlier"} page typing through a delete`,
    ["Typed notes"]
  );
  if (document === undefined) throw new Error("one document");
  const issueKey = document.path.split("/")[2] ?? "";
  const listRead = new RegExp(`^/api/v[12]/issues/${issueKey}(/artifacts)?(\\?|$)`, "u");
  const context = await splitContext(browser, "b", "a");
  const named = capable ? [] : watchCapability(context);
  let typist: Typist | undefined;
  let refreshes: HeldRequests | undefined;
  try {
    if (!s1Smoke) await setDocumentDeleteFlag("a", "on");
    const page = await context.newPage();
    const sockets = watchDocumentSockets(page, document.id);
    let readonlyBaseline: { text: string; rows: StoredEditRow[] } | undefined;
    const capablePage = capable ? await openBuildBPage(page, document, "a", "current") : undefined;
    if (capablePage?.scope === "readonly") {
      readonlyBaseline = {
        text: await checkedStoredText(document, "before the read-only lifecycle"),
        rows: await storedRows(page, document.id),
      };
    }
    const scope =
      capablePage?.scope ??
      (await loadEarlierPage(page, "a", document, named, {
        phase: "earlier input initial",
        scopeAssertion: "the socket gets its expected scope",
        beforeOpen: async (expected) => {
          if (expected === "read-write") return;
          if (dual) {
            const reason = "NORESULT: the count-0 replay needs the earlier page's writable socket";
            note("control", reason);
            throw new Error(reason);
          }
          const seedUrl = new URL("/__e2e-earlier-input-seed", baseUrl).href;
          await page.route(seedUrl, (route) =>
            route.fulfill({
              contentType: "text/html",
              body: "<!doctype html><title>Saved edit</title>",
            })
          );
          await page.goto(seedUrl);
          const row = await seedCountZeroRow(page, document, "An earlier saved edit");
          const rows = await storedRows(page, document.id);
          expect(rows, "a saved count-zero row exists before the read-only socket opens").toEqual([
            row,
          ]);
          readonlyBaseline = {
            text: await checkedStoredText(document, "before the read-only lifecycle"),
            rows,
          };
        },
      }));
    const writable = scope === "read-write";
    const sameEditor = await originalEditor(page);
    if (dual || (!capable && inputControl === "4410")) {
      await setSafeDeleteSwitches("a", dual ? replaySwitches : { earlier_page_close_4410: true });
    }
    if (dual) {
      refreshes = await holdRequests(
        page,
        "GET",
        new RegExp(
          `^https?://[^/]+/api/v[12]/(?:issues/${issueKey}(?:/artifacts(?:/[^/?]+)?)?|` +
            `artifacts/${document.id}(?:/(?:text|blocks))?)(?:\\?|$)`,
          "u"
        ),
        (request) => request.headers()["x-e2e-replay-list-read"] !== "1"
      );
    }
    const rereadLists = async (action: string) => {
      const latestPageTime = await page.evaluate(() => Date.now());
      await page.clock.setFixedTime(latestPageTime + 31_000);
      await context.setOffline(true);
      await sleep(500);
      const mark = (await proxiedRequests()).length;
      if (dual) {
        await context.setOffline(false);
        await focusReturnedPage(page);
        const status = await page.evaluate(async (key) => {
          const response = await fetch(
            `/api/v1/issues/${key}?artifacts=documents&versions=latest`,
            {
              cache: "no-store",
              headers: { "x-e2e-replay-list-read": "1" },
            }
          );
          await response.arrayBuffer();
          return response.status;
        }, issueKey);
        const read = (await proxiedRequests())
          .slice(mark)
          .find(
            ({ method, path, upstream }) =>
              upstream === "a" && method === "GET" && listRead.test(path)
          );
        if (read === undefined || status !== 200) {
          unknown(`the control's list read after ${action} did not answer 200 from Dispatch A`);
        }
        note(`${action} list read (control)`, JSON.stringify(read));
        return;
      }
      const answer = page
        .waitForResponse(
          (response) => {
            const url = new URL(response.url());
            return (
              response.request().method() === "GET" &&
              listRead.test(`${url.pathname}${url.search}`) &&
              response.status() === 200
            );
          },
          { timeout: 14_000 }
        )
        .catch(() => undefined);
      await context.setOffline(false);
      await focusReturnedPage(page);
      const read = await waitForReading(
        async () =>
          (await proxiedRequests())
            .slice(mark)
            .find(
              (entry) =>
                entry.upstream === "a" && entry.method === "GET" && listRead.test(entry.path)
            ),
        `build B's page did not reread its document list after the ${action} and the online and focus events`,
        14_000
      );
      if ((await answer) === undefined) {
        unknown(`build B's list read after the ${action} did not return a readable answer`);
      }
      note(`${action} list read`, JSON.stringify(read));
    };
    if (writable) {
      typist = await typeSteadily(page);
      await expect(documentEditor(page).locator("p").last()).toHaveText(/^[a-z]+$/u);
    } else {
      await expectTypingRefused(page, document, "Input attempted on the earlier read-only page");
    }
    const prior = await documentSockets(baseUrl, document.id);
    const open = prior.filter((socket) => socket.upstream === "a" && socket.open);
    if (open.length !== 1)
      unknown(`expected one open document socket before the delete, found ${open.length}`);
    const initial = open[0];
    if (!initial) unknown("no open document socket before the delete");
    if (
      capablePage !== undefined &&
      (initial.id !== capablePage.id ||
        !new URL(initial.path, baseUrl).searchParams
          .get("web_capabilities")
          ?.split(",")
          .includes("document-delete"))
    ) {
      unknown("the document socket open when the delete starts is not the measured capable socket");
    }
    if (s1Smoke) await setTestDocumentMark(onA, document.id, "mark");
    else await deleteWrittenDocument(onA, document.id);
    typist?.deleted();
    if (!dual) {
      const closed = await pollReading(
        async () =>
          (await documentSockets(baseUrl, document.id)).find(({ id }) => id === initial.id)?.closed,
        expectTimeout
      );
      if (!capable) await expectNoDeleteCloses(document.id);
      const expectedClose = capable ? 4410 : 4412;
      note(
        "input delete close",
        JSON.stringify({ socketId: initial.id, expectedClose, observed: closed?.code })
      );
      const assertion = capable
        ? "the document socket that is open when the delete starts receives 4410"
        : "the socket open when the delete starts receives 4412";
      expect(closed?.code, assertion).toBe(expectedClose);
    }
    await rereadLists("delete");
    if (s1Smoke) await setTestDocumentMark(onA, document.id, "clear");
    else await restoreWrittenDocument(onA, document.id);
    const restoredAt = Date.now();
    await rereadLists("restore");
    if (readonlyBaseline !== undefined) {
      const storedAfter = await checkedStoredText(document, "after the read-only lifecycle");
      const rowsAfter = await storedRows(page, document.id);
      expect(storedAfter).toBe(readonlyBaseline.text);
      expect(rowsAfter, "read-only saved row keys and bytes stay").toEqual(readonlyBaseline.rows);
      if (!capable) {
        expectEarlierPage(named);
        await expectNoDeleteCloses(document.id);
      }
      note(
        "input read-only result",
        JSON.stringify({ rowsBefore: readonlyBaseline.rows.length, rowsAfter: rowsAfter.length })
      );
      return;
    }
    if (typist === undefined) throw new Error("the writable input sequence did not start");
    if (dual) {
      if (refreshes?.count() === 0) unknown("the control did not hold any editor refreshes");
      await sameEditor();
      expectEarlierPage(named);
      await witnessOldReplay(sockets, restoredAt, ({ sent }) =>
        sent.map(({ frame }) => updateText(frame)).find((text) => /\d/u.test(text))
      );
      await sameEditor();
      const stored = await checkedStoredText(document, "after the restore", (text) =>
        /\d/u.test(text)
      );
      expect(stored, "doc_updates holds nothing that the page typed after the delete").not.toMatch(
        /\d/u
      );
    }
    await page.waitForTimeout(3_000);
    const typed = await typist.stop();
    typist = undefined;
    if (!capable) expectEarlierPage(named);

    const closes = await documentCloses(document.id);
    const rows = await storedRows(page, document.id);
    const { keptText, storedTextBeforeReload } = await checkedStoredDocument(
      document,
      "after the earlier page typed",
      (stored, text) => ({
        keptText: documentTextWithUpdates(
          stored,
          rows.map(({ update }) => Uint8Array.from(update))
        ),
        storedTextBeforeReload: text,
      })
    );
    const { accepted, pressed, shown } = typed;
    const afterDelete = accepted.replace(/\D/gu, "");
    note(
      "what it typed",
      JSON.stringify({ accepted, closes, keptText, pressed, rows: rows.length, shown })
    );
    if (!capable) {
      expect(
        storedTextBeforeReload,
        "doc_updates holds nothing that the page typed after the delete"
      ).not.toMatch(/\d/u);
    }
    if (accepted === "") unknown("the writable editor registered no trusted typing");
    expect(
      keptText.split("\n"),
      "each character that reached the page's document is in a saved row or in doc_updates"
    ).toContain(accepted);
    if (shown !== accepted) {
      unknown("the original typing paragraph did not show the full sequence of its input events");
    }
    if (capable) return;
    await expectNoDeleteCloses(document.id);
    if (afterDelete === "") unknown("the earlier editor did not take any typing after the delete");

    await pinContext(context, "a", "a");
    await expectDocumentSocket(document, sockets, "a", "a", "earlier input current reload", () =>
      page.reload()
    );
    const line = page.getByRole("link", { name: "Unsent edits that could not be sent" });
    await expect(line).toBeVisible({ timeout: 30_000 });
    await line.click();
    await expect(page).toHaveURL(new RegExp(`/unsent-edits/${document.id}(?:\\?|$)`, "u"));
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved before this document's last delete" })
    ).toBeVisible();
    const previews = panel
      .locator('[data-kept-reason="before-delete"]')
      .locator('[data-testid="kept-edit"]:visible')
      .locator("p:visible")
      .filter({ hasText: /^Position unknown:/u });
    await expect
      .poll(async () => (await previews.allInnerTexts()).join("").replace(/\D/gu, ""), {
        message: "the kept panel shows the earlier page's captured post-delete typing",
      })
      .toBe(afterDelete);
  } finally {
    await typist?.stop().catch(() => undefined);
    await refreshes?.release();
    await context.close();
    if (dual || (!capable && inputControl === "4410")) await setSafeDeleteSwitches("a", {});
    if (!s1Smoke) await setDocumentDeleteFlag("a", "off");
  }
}

export async function earlierInput({ browser }: { browser: Browser }): Promise<void> {
  await inputThroughDelete(browser, false);
}

export async function capableInput({ browser }: { browser: Browser }): Promise<void> {
  await inputThroughDelete(browser, true);
}

interface StaleTyped {
  readonly pressed: readonly number[];
  readonly text: string;
  readonly shown: number;
}

function typeSteadilyDuringReconnect(page: Page, everyMs: number): { stop(): Promise<StaleTyped> } {
  const letters = "abcdefghijklmnopqrstuvwxyz";
  const pressed: number[] = [];
  let shown = 0;
  let typing = true;
  const typedText = () =>
    Array.from({ length: pressed.length }, (_, at) => letters[at % letters.length]).join("");
  const presses = (async () => {
    pressed.push(Date.now());
    await typeAtEnd(page, "a");
    while (typing) {
      await sleep(everyMs);
      const at = Date.now();
      await page.keyboard.press(letters[pressed.length % letters.length] ?? "a");
      pressed.push(at);
    }
  })();
  const reads = (async () => {
    while (typing) {
      const last = await documentEditor(page)
        .locator("p")
        .last()
        .textContent({ timeout: 500 })
        .catch(() => null);
      if (last !== null && last.length > shown && typedText().startsWith(last)) shown = last.length;
      await sleep(50);
    }
  })();
  return {
    async stop() {
      typing = false;
      await Promise.all([presses, reads]);
      return { pressed: [...pressed], shown, text: typedText() };
    },
  };
}

function typedRun(text: string, typed: string): number {
  return Math.max(
    0,
    ...text
      .split("\n")
      .filter((line) => typed.startsWith(line))
      .map((line) => line.length)
  );
}

async function onlineAndFocused(page: Page): Promise<void> {
  await page.context().setOffline(true);
  await page.waitForFunction(() => !navigator.onLine);
  await page.context().setOffline(false);
  await page.evaluate(() => {
    document.dispatchEvent(new Event("visibilitychange"));
    window.dispatchEvent(new Event("focus"));
  });
}

async function staleReconnectEarlierInput(browser: Browser): Promise<void> {
  test.setTimeout(40_000);
  requireEarlierBuild();
  const [document] = await savedEditDocuments(
    "An earlier page typing through a delete",
    ["StaleTyped notes"],
    "XC"
  );
  if (document === undefined) throw new Error("one document");
  const issueKey = document.path.split("/")[2] ?? "";
  const issueListPaths = [`/api/v1/issues/${issueKey}`, `/api/v2/issues/${issueKey}`];
  const context = await splitContext(browser, "b", "a");
  const named = watchCapability(context);
  const page = await context.newPage();
  let typist: { stop(): Promise<StaleTyped> } | undefined;
  try {
    await setDocumentDeleteFlag("a", "on");
    await page.clock.install();
    await page.addInitScript((documentId) => {
      window.WebSocket = new Proxy(window.WebSocket, {
        construct(target, args, newTarget) {
          const url = new URL(String(args[0]), window.location.href);
          if (
            url.host !== window.location.host ||
            url.pathname !== `/ws/doc/${documentId}` ||
            url.searchParams.has("delete_count")
          ) {
            return Reflect.construct(target, args, newTarget);
          }
          url.searchParams.set("delete_count", "0");
          return Reflect.construct(target, [url.toString(), ...args.slice(1)], newTarget);
        },
      });
    }, document.id);
    const transport = await documentTransport(page);
    const textRead = new RegExp(`/api/v[12]/artifacts/${document.id}/text(?:\\?|$)`, "u");
    let beforeDeleteText: APIResponse | undefined;
    await page.route(textRead, async (route) => {
      if (beforeDeleteText === undefined) {
        beforeDeleteText = await route.fetch();
        expect(beforeDeleteText.status(), "the original document text read").toBe(200);
      }
      await route.fulfill({ response: beforeDeleteText });
    });
    let latestListRead: Request | undefined;
    const pendingListReads = new Set<Request>();
    const listReadsAt: number[] = [];
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      if (request.method() === "GET" && issueListPaths.includes(pathname)) {
        listReadsAt.push(Date.now());
        latestListRead = request;
        pendingListReads.add(request);
      }
    });
    const endListRead = (request: Request) => {
      pendingListReads.delete(request);
    };
    page.on("requestfinished", endListRead);
    page.on("requestfailed", endListRead);
    const scope = await loadEarlierPage(page, "a", document, named, {
      phase: "stale count-0 initial",
      scopeAssertion: "the stale reconnect page gets its expected scope",
    });
    if (scope === "readonly") {
      await tryReadOnlyInput(
        page,
        document,
        "The read-only page has no count-zero typing to replay"
      );
      expectEarlierPage(named);
      note("stale reconnect read-only result", JSON.stringify({ scope, replayed: false }));
      return;
    }
    expectEarlierPage(named);
    const documentSockets = async () =>
      (await socketsProxied()).filter((socket) =>
        socket.path.startsWith(`/ws/doc/${document.id}?`)
      );
    const documentCloses = async () =>
      (await documentSockets()).flatMap((socket) =>
        socket.closed === undefined ? [] : [socket.closed.code]
      );
    typist = typeSteadilyDuringReconnect(page, 10);
    await expect
      .poll(() => storedText(document.id), {
        message: "Dispatch has stored typing before the delete",
      })
      .toMatch(/\nabc/u);
    const readsBefore: { action: string; generation: number; ageMs: number }[] = [];
    const readsAfter: string[][] = [];
    const meet = async (change: () => Promise<void>, what: string): Promise<number> => {
      await expect
        .poll(() => pendingListReads.size, {
          message: `the earlier page has no issue list read in flight before ${what}`,
        })
        .toBe(0);
      const generation = listReadsAt.length;
      const response = await latestListRead?.response();
      if (!response?.ok()) {
        throw new Error(`the earlier page has no successful issue list read before ${what}`);
      }
      expect(
        await response.finished(),
        `the issue list response finished before ${what}`
      ).toBeNull();
      const observedAt = await page.evaluate(() => Date.now());
      await ageEarlierPageReads(page);
      const ageMs = (await page.evaluate(() => Date.now())) - observedAt;
      expect(listReadsAt.length, `no newer issue list read before ${what}`).toBe(generation);
      expect(ageMs, `the earlier page's issue list is stale before ${what}`).toBeGreaterThanOrEqual(
        EARLIER_LIST_STALE_AGE_MS
      );
      readsBefore.push({ action: what, generation, ageMs });
      await change();
      const changedAt = Date.now();
      await page.waitForTimeout(2_000);
      expect(
        (await documentCloses()).filter((code) => code === 4409 || code === 4410),
        "no 4409 and no 4410 close"
      ).toEqual([]);
      await ageEarlierPageReads(page);
      const mark = (await proxiedRequests()).length;
      const eventsAt = Date.now();
      await onlineAndFocused(page);
      await expect
        .poll(() => listReadsAt.at(-1) ?? 0, {
          message: `UNKNOWN: ${builds.b}'s page read no issue list after the events that followed the ${what}`,
          timeout: 10_000,
        })
        .toBeGreaterThanOrEqual(eventsAt);
      readsAfter.push(
        (await proxiedRequests())
          .slice(mark)
          .filter((read) => read.method === "GET")
          .map((read) => read.path)
      );
      return changedAt;
    };
    transport.hold();
    const deletedAt = await meet(() => deleteWrittenDocument(onA, document.id), "delete");
    const socketsDuringDelete = async () =>
      (await documentSockets()).filter(
        ({ openedAt, upstream }) => upstream === "a" && openedAt >= deletedAt
      );
    const trafficWhileDeleted = {
      sockets: await socketsDuringDelete(),
    };
    const restoredAt = await meet(() => restoreWrittenDocument(onA, document.id), "restore");
    await transport.release();
    const staleSockets = async () =>
      (await documentSockets()).filter(
        ({ openedAt, path, upstream }) =>
          upstream === "a" &&
          openedAt >= restoredAt &&
          new URL(path, baseUrl).searchParams.get("delete_count") === "0"
      );
    await expect
      .poll(
        async () => {
          if ((await staleSockets()).length > 0) return true;
          await page.clock.fastForward(RECONNECT_SPREAD_MS);
          return false;
        },
        { message: "Dispatch A sees delete_count=0 after the restore", timeout: 8_000 }
      )
      .toBe(true);
    await page.waitForTimeout(3_000);
    const typed = await typist.stop();
    typist = undefined;
    expectEarlierPage(named);

    const closes = await documentCloses();
    const rows = await storedRows(page, document.id);
    const { storedRun, keptRun } = await withStoredDocument(document.id, (stored) => ({
      storedRun: typedRun(documentText(stored), typed.text),
      keptRun: typedRun(
        documentTextWithUpdates(
          stored,
          rows.map((row) => Uint8Array.from(row.update))
        ),
        typed.text
      ),
    }));
    const beforeDelete = typed.pressed.filter((at) => at < deletedAt).length;
    const record = {
      beforeDelete,
      closes,
      keptRun,
      pressed: typed.pressed.length,
      readsAfter,
      readsBefore,
      rows: rows.length,
      shown: typed.shown,
      staleSocketsAfterRestore: (await staleSockets()).map(({ path, closed }) => ({
        closed,
        path,
      })),
      storedRun,
      typedAfterTheDeleteAndSaved: Math.max(0, keptRun - beforeDelete),
      trafficWhileDeleted,
    };
    console.log(`safe delete: earlier page keeps its rows: ${JSON.stringify(record)}`);
    test.info().annotations.push({ description: JSON.stringify(record), type: "what it typed" });
    expect(
      closes.filter((code) => code === 4409 || code === 4410),
      "no 4409 and no 4410 close"
    ).toEqual([]);
    expect(
      keptRun,
      "each character that reached the page's document is in a saved row or in doc_updates"
    ).toBeGreaterThanOrEqual(typed.shown);
    expect(keptRun, "the earlier page kept typing after the delete").toBeGreaterThan(beforeDelete);
    expect(
      storedRun,
      "doc_updates holds nothing that the page typed after the delete"
    ).toBeLessThanOrEqual(beforeDelete);

    await page.unroute(textRead);
    await pinContext(context, "a", "a");
    await page.reload();
    const line = page.getByRole("link", { name: "Unsent edits that could not be sent" });
    await expect(line).toBeVisible({ timeout: 30_000 });
    await line.click();
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved before this document's last delete" })
    ).toBeVisible();
    await expect(panel.getByTestId("kept-edit").first()).toBeVisible();
  } finally {
    await typist?.stop().catch(() => undefined);
    await context.close();
    await setDocumentDeleteFlag("a", "off");
  }
}

export async function staleEarlierReconnect({ browser }: { browser: Browser }): Promise<void> {
  await staleReconnectEarlierInput(browser);
}
