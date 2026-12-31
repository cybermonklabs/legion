import { spawnSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { withoutReadCredentials } from "./acceptance/production-read-receipt";
import { baseUrl } from "./api";
import { releaseSmokeDocument } from "./cross-build-delete-smoke";
import {
  checkedStoredText,
  documentRead,
  editBatch,
  expectDeletedRead,
  expectDocumentSocket,
  expectTypingRefused,
  generationControl,
  onA,
  openWritable,
  seedQueuedWrite,
  typedRows,
  waitForReading,
} from "./cross-build-document-admission";
import {
  builds,
  checkedStoredDocument,
  envoyDir,
  failedRegion,
  measuredLoad,
  note,
  pinContext,
  predictDocumentScope,
  readProcessCommit,
  savedEditDocuments,
  socketsProxied,
  splitContext,
  unknown,
} from "./cross-build-test-helpers";
import { pinnedUser } from "./document-delete-processes";
import { connectedDot, type DocumentTransport, documentEditor, documentTransport } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { binaryB, type DispatchProcess, entryChunkOf, webDistOf } from "./harness-processes";
import { issuePage } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import {
  admissionMeetsRemoval,
  answerOf,
  deleteRows,
  hasSavedEdit,
  keptEditEntry,
  missingSavedEdits,
  openedOffline,
  openKeptEditsFromInbox,
  removedDocument,
  rowName,
  rowsStay,
  type SavedEditDocument,
  storedRows,
} from "./kept-edits";
import { outage } from "./keyed-writes";
import { registeredInstance, restoreProcesses, startProcess, stopProcess } from "./process-control";
import { documentSockets, matchProxyResponse } from "./proxy-client";
import { databaseUrl, sql } from "./psql";
import type { CapturedAnswers, ProxiedRequest } from "./round-robin-proxy";
import {
  deleteWrittenDocument,
  documentRemovalRequest,
  restoreWrittenDocument,
  setDocumentDeleteFlag,
  setSafeDeleteSwitches,
} from "./safe-delete";
import { readLiveFleet } from "./schema-admission";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
import { watchDocumentSockets } from "./witness/doc-wire";
import { updateMembership } from "./witness/shadow";

const rollbackB = { process: "b" } as const;

async function observePreviousRelease(binary: string): Promise<string> {
  const requested = process.env.DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE;
  if (requested === undefined || !/^[0-9a-f]{40}$/u.test(requested)) {
    unknown("DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE must name the full Dispatch B release commit");
  }
  const archive = join(dirname(binary), "COMMIT");
  let installed: string;
  try {
    installed = readFileSync(archive, "utf8").trim();
  } catch (error) {
    unknown(`could not read Dispatch B's release identity from ${archive}: ${String(error)}`);
  }
  if (!/^[0-9a-f]{40}$/u.test(installed)) unknown(`${archive} does not name a full commit`);
  if (installed !== requested) {
    unknown(`Dispatch B's archive names ${installed}, but the run requested ${requested}`);
  }
  const served = await readProcessCommit("b");
  expect(served, "Dispatch B serves the commit in its executable archive").toBe(installed);
  note("previous release", served);
  return served;
}

function runVersions(binary: string) {
  const result = spawnSync(binary, ["versions"], {
    encoding: "utf8",
    env: { ...withoutReadCredentials({ PATH: process.env.PATH }), DATABASE_URL: databaseUrl() },
    timeout: 15_000,
  });
  const output = `${result.stdout ?? ""}${result.stderr ?? ""}`;
  console.log(
    `versions from ${binary} exited ${result.status ?? result.signal ?? "without an exit"}:\n${output}`
  );
  if (result.error !== undefined) throw result.error;
  return { output, status: result.status };
}

function versionsWithoutFiles(output: string): string[] {
  return Array.from(
    output.matchAll(/^versions: NO FILE version (\d+):/gmu),
    ([, version]) => version
  ).sort();
}

function expectS1MergeVersions(missingInRelease: readonly string[]): void {
  const binary = process.env.DISPATCH_E2E_VERSIONS_BINARY;
  if (!binary) unknown("DISPATCH_E2E_VERSIONS_BINARY must name the S1 merge executable");
  const merge = readFileSync(join(dirname(binary), "COMMIT"), "utf8").trim();
  expect(merge, "the versions control uses the S1 merge commit").toBe(
    "723e5a6f5a7f9e100793148c50355ecf8657618c"
  );
  const sha256 = createHash("sha256").update(readFileSync(binary)).digest("hex");
  expect(sha256, "the versions control uses the independently pinned S1 merge executable").toBe(
    "179978af4739b167a17cca133b088b244b4d6eec6f4b35e8a21c2df90163cbc4"
  );
  note("rollback S1 merge executable", JSON.stringify({ merge, sha256 }));
  const versions = runVersions(binary);
  expect(versions.status, "the S1 merge's versions exits 1").toBe(1);
  expect(versions.output, "the S1 merge prints no REFUSED line").not.toMatch(
    /^versions: REFUSED/mu
  );
  const missing = versionsWithoutFiles(versions.output);
  const alsoAbsent = missing.filter((version) => !missingInRelease.includes(version));
  expect(alsoAbsent, "the S1 merge names a missing version that the release holds").toContain(
    "20261221025214"
  );
  note(
    "rollback S1 merge control",
    JSON.stringify({ merge, sha256, versionsExit: versions.status, missing, alsoAbsent })
  );
}

function rollbackMigrationDelta(previous: string, servedHead: string) {
  const input = process.env.DISPATCH_E2E_ROLLBACK_MIGRATION_DELTA;
  let paths: string;
  if (input === undefined) {
    const diff = spawnSync(
      "git",
      [
        "diff",
        "--diff-filter=A",
        "--name-only",
        previous,
        "HEAD",
        "--",
        "packages/envoy/internal/dispatch/store/migrations/*.up.sql",
      ],
      {
        cwd: join(envoyDir, "../.."),
        encoding: "utf8",
        env: withoutReadCredentials(process.env),
        timeout: 10_000,
      }
    );
    if (diff.status !== 0) {
      throw new Error(
        `UNKNOWN: cannot read the rollback migration delta: ${diff.error ?? diff.stderr}`
      );
    }
    paths = diff.stdout;
  } else {
    const [s1, s2, ...files] = readFileSync(input, "utf8").split("\n");
    expect(s1, "the delta uses the release served by Dispatch B").toBe(`S1 ${previous}`);
    expect(s2, "the delta names a full S2 commit").toMatch(/^S2 [0-9a-f]{40}$/u);
    if (servedHead !== "") {
      expect(s2, "the delta uses the commit served by Dispatch A").toBe(`S2 ${servedHead}`);
    }
    note("rollback migration commits", `${s1}; ${s2}`);
    paths = files.join("\n");
  }
  const migrations = paths
    .trimEnd()
    .split("\n")
    .filter(Boolean)
    .map((path) => {
      const version =
        /^packages\/envoy\/internal\/dispatch\/store\/migrations\/(\d+)_[^/]+\.up\.sql$/u.exec(
          path
        )?.[1];
      if (version === undefined) throw new Error(`UNKNOWN: invalid migration path ${path}`);
      return { path, version };
    });
  note("rollback migrations", JSON.stringify(migrations));
  return migrations;
}

export async function rollback({ browser }: { browser: Browser }): Promise<void> {
  await runRollback(browser, false);
}

export async function rollbackKeepsSavedEdits({ browser }: { browser: Browser }): Promise<void> {
  test.setTimeout(60_000);
  if (binaryB === undefined) unknown("Dispatch B has no rollback executable");
  const previous = await observePreviousRelease(binaryB);
  const previousEntry = entryChunkOf(join(dirname(binaryB), "web"));
  const [document] = await savedEditDocuments("Saved edits through a rollback", ["Rollback notes"]);
  if (document === undefined) throw new Error("rollback needs a written document");
  const context = await splitContext(browser, "a", "a");
  try {
    const current = await openedOffline(context, document);
    await pinContext(context, "b", "b");
    const earlier = await openedOffline(context, document);
    const entryScript = 'head > script[type="module"][src^="/assets/"]';
    const currentEntry = entryChunkOf(webDistOf("a"));
    await expect(current.page.locator(entryScript)).toHaveAttribute("src", currentEntry);
    await expect(earlier.page.locator(entryScript)).toHaveAttribute("src", previousEntry);

    const currentText = "Typed in the current build.";
    const previousText = "Typed in the previous release.";
    const currentRows = await current.type(currentText);
    const previousRows = await earlier.type(previousText);
    const saved = [...currentRows, ...previousRows];
    expect(
      await missingSavedEdits(earlier.page, document.id, saved),
      "both builds saved their offline typing"
    ).toEqual([]);
    await current.page.close();
    await earlier.page.close();

    const previousPage = await context.newPage();
    try {
      await stopProcess("a");
      const instance = registeredInstance("b");
      await expect
        .poll(
          async () =>
            (await readLiveFleet(sql)).map(({ commit, instance }) => ({ commit, instance })),
          { message: "the supported previous release is the only live server", timeout: 16_000 }
        )
        .toEqual([{ commit: previous, instance }]);
      const answer = await admissionMeetsRemoval(previousPage, document.id, () =>
        previousPage.goto(document.path)
      );
      const { code } = await answerOf(answer);
      expect(code, "the previous release's text read gets the missing-document answer").toBe(
        "404 ARTIFACT_TEXT_NOT_FOUND"
      );
      await expect(previousPage.locator(entryScript)).toHaveAttribute("src", previousEntry);
      await expect(removedDocument(previousPage)).toBeVisible();
      await deleteRows(previousPage, previousRows);
      await rowsStay(
        previousPage,
        document.id,
        saved,
        "the previous release's 404 keeps both builds' saved rows"
      );
    } finally {
      await restoreProcesses();
    }

    await pinContext(context, "a", "a");
    const panel = await openKeptEditsFromInbox(previousPage, document.id);
    await expect(previousPage.locator(entryScript)).toHaveAttribute("src", currentEntry);
    await expect(keptEditEntry(panel, currentText)).toBeVisible();
    await expect(keptEditEntry(panel, previousText)).toBeVisible();
  } finally {
    await context.close();
  }
}

export async function rollbackS1Merge({ browser }: { browser: Browser }): Promise<void> {
  if (!process.env.DISPATCH_E2E_VERSIONS_BINARY) {
    unknown("DISPATCH_E2E_VERSIONS_BINARY must name the S1 merge executable");
  }
  await runRollback(browser, true);
}

async function runRollback(browser: Browser, verifyS1Merge: boolean): Promise<void> {
  test.setTimeout(40_000);
  if (binaryB === undefined) unknown("Dispatch B has no versions executable");
  const previous = await observePreviousRelease(binaryB);
  const servedHead = await readProcessCommit("a");
  await setDocumentDeleteFlag("a", "on");
  try {
    const [deleted, restored] = await savedEditDocuments("Rollback to the previous release", [
      "Deleted notes",
      "Restored notes",
    ]);
    if (deleted === undefined || restored === undefined) {
      throw new Error("rollback needs two written documents");
    }
    await deleteWrittenDocument(onA, deleted.id);
    await deleteWrittenDocument(onA, restored.id);
    await restoreWrittenDocument(onA, restored.id);

    await stopProcess("a");
    await stopProcess("b");
    const migrations = rollbackMigrationDelta(previous, servedHead);
    const { status: versionsStatus, output: versionsOutput } = runVersions(binaryB);
    expect(versionsOutput, "versions prints no REFUSED line").not.toMatch(/^versions: REFUSED/mu);
    const missingInRelease = versionsWithoutFiles(versionsOutput);
    expect(missingInRelease, "the NO FILE version numbers equal the delta").toEqual(
      migrations.map(({ version }) => version).sort()
    );
    if (migrations.length === 0) {
      expect(versionsStatus, "versions exits 0 when the migration delta is empty").toBe(0);
    } else {
      expect(versionsStatus, "versions exits 1").toBe(1);
    }
    if (verifyS1Merge) expectS1MergeVersions(missingInRelease);
    await startProcess("b");
    const gone = await documentRead(deleted.id, "b");
    note(
      "rollback S1 deleted read",
      `GET ${new URL(gone.url).pathname} ${gone.status} ${await gone.clone().text()}`
    );
    await expectDeletedRead(gone);
    const live = await documentRead(restored.id, "b");
    expect(live.status, "the restored document reads as live").toBe(200);
    expect((await live.json()).markdown).toContain(restored.shows);
    const refused = await documentRemovalRequest(rollbackB, deleted.id, "restore");
    expect(refused.status, "the previous release cannot restore the deleted document").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "RESTORE_NOT_AVAILABLE" });
    const context = await pinnedUser(browser, "alice", "b");
    try {
      await openWritable(context, restored);
    } finally {
      await context.close();
    }
  } finally {
    await restoreProcesses();
    await setDocumentDeleteFlag("a", "off");
  }
}

async function readCapturedEdits(path: string) {
  const response = await fetch(new URL("/_proxy/answers", baseUrl));
  expect(response.status, "the proxy's captured answers are readable").toBe(200);
  const capture: CapturedAnswers = await response.json();
  const matches = ({ method, path: requestPath }: ProxiedRequest) =>
    method === "POST" && requestPath === path;
  return { answers: capture.answers.filter(matches), waiting: capture.waiting.filter(matches) };
}

async function expectRestoreEventOfPreviousPage(
  browser: Browser,
  issue: string,
  name: string
): Promise<void> {
  for (const view of ["Activity", "History"]) {
    const context = await splitContext(browser, "b", "a");
    const errors: string[] = [];
    try {
      if (view === "History") await withIssuePage(context, "alice");
      const page = await context.newPage();
      page.on("pageerror", (error) => {
        if (error.name === "TypeError") errors.push(error.message);
      });
      page.on("console", (message) => {
        if (message.type() === "error" && /\bTypeError\b/u.test(message.text())) {
          errors.push(message.text());
        }
      });
      await measuredLoad(page, "b", "a", () => page.goto(`/issues/${issue}/activity`));
      await expect(
        failedRegion(page),
        `the previous page's ${view} has no failed region`
      ).toHaveCount(0);
      if (view === "History") {
        await expect(issuePage(page), "History is in the issue outline").toBeVisible();
      } else {
        await expect(
          page.getByRole("tab", { exact: true, name: "Activity", selected: true })
        ).toBeVisible();
      }
      const activity = page.getByRole("list", { name: "Issue activity" });
      await expect(activity, `the previous page draws ${view}`).toBeVisible();
      await expect(
        activity.getByText(new RegExp(`restored\\s+${name}`, "iu")),
        `the previous page draws the restore in ${view}`
      ).toBeVisible();
      expect(errors, `${view} raised no TypeError`).toEqual([]);
    } finally {
      await context.close();
    }
  }
}

export async function expectPageReconnect(
  document: SavedEditDocument,
  transport: DocumentTransport,
  page: DispatchProcess,
  server: DispatchProcess,
  online: () => Promise<void>,
  {
    serving,
    phase = `${builds[page]} reconnects to ${builds[server]}`,
  }: {
    serving?: readonly DispatchProcess[];
    phase?: string;
  } = {}
): Promise<boolean> {
  const { reading, scope: expected } = await predictDocumentScope(page, server, document, serving);
  const sockets = () =>
    transport
      .connectedSockets()
      .filter(({ url }) => new URL(url).pathname === `/ws/doc/${document.id}`);
  const start = sockets().length;
  const prior = new Set((await documentSockets(baseUrl, document.id)).map(({ id }) => id));
  const inputs = { phase, document: document.id, ...reading };
  note("socket-schema-prediction", JSON.stringify({ ...inputs, expected }));
  await online();

  const first = await waitForReading(
    () => sockets()[start],
    `${phase}: no socket opened`,
    expectTimeout
  );
  const countOf = ({ url }: { url: string }) => new URL(url).searchParams.get("delete_count");
  const authenticated = (id: number) =>
    transport
      .serverFrames()
      .find(
        (frame) => frame.socket === id && frame.document === document.id && frame.auth?.kind === 2
      );
  let current = first;
  const firstCount = countOf(first);
  if (firstCount === "0" || firstCount === null) {
    const close = await waitForReading(
      () => transport.closes().find(({ socket }) => socket === first.id),
      `${phase}: the count-0 socket did not close`,
      expectTimeout
    );
    const auth = authenticated(first.id);
    note(
      "socket-schema",
      JSON.stringify({
        ...inputs,
        socket: first.id,
        count: firstCount,
        expected: null,
        observed: {
          kind: "closed-before-authentication",
          code: close.code,
          authenticated: auth !== undefined,
        },
      })
    );
    expect(
      close,
      `${phase}: the stale socket closes with 4410 before authentication`
    ).toMatchObject({
      by: "server",
      code: 4410,
    });
    expect(auth, `${phase}: the stale socket receives no Authenticated frame`).toBeUndefined();
    current = await waitForReading(
      () => sockets()[start + 1],
      `${phase}: no fresh socket followed the stale close`,
      expectTimeout
    );
  }
  expect(countOf(current), `${phase}: the fresh socket names count 1`).toBe("1");
  const fresh = await waitForReading(
    () => authenticated(current.id),
    `${phase}: the fresh socket did not authenticate`,
    expectTimeout
  );
  const upstream = (await documentSockets(baseUrl, document.id)).filter(({ id }) => !prior.has(id));
  for (const attempt of first === current ? [current] : [first, current]) {
    const url = new URL(attempt.url);
    const matching = upstream.filter(({ path }) => path === `${url.pathname}${url.search}`);
    expect(matching, `${phase}: socket ${attempt.id} has one proxy record`).toHaveLength(1);
    const record = matching[0];
    expect(record?.upstream, `${phase}: socket ${attempt.id} went to Dispatch ${server}`).toBe(
      server
    );
    if (attempt !== current) {
      expect(
        record?.closed?.code,
        `${phase}: Dispatch ${server} closed the stale socket with 4410`
      ).toBe(4410);
    }
  }
  const observed = { kind: "authenticated", scope: fresh.auth?.scope };
  note(
    "socket-schema",
    JSON.stringify({ ...inputs, socket: current.id, count: 1, expected, observed })
  );
  expect(observed.scope, `${phase}: the page gets its expected scope`).toBe(expected);
  return expected === "read-write";
}

export async function rollbackPages({ browser }: { browser: Browser }): Promise<void> {
  test.setTimeout(40_000);
  const commit = await readProcessCommit("a");
  const fleet = await readLiveFleet(sql);
  note("initial live registry", JSON.stringify({ dispatchA: commit, fleet }));
  if (binaryB === undefined) unknown("Dispatch B has no rollback executable");
  await observePreviousRelease(binaryB);
  const contexts: BrowserContext[] = [];
  try {
    const { issue, document, name } = await releaseSmokeDocument("Pages across releases");
    const originalText = `${name}\n${document.shows}`;
    const editsPath = `/api/v1/artifacts/${document.id}/edits`;
    const queued = `Queued before delete ${randomUUID()}`;
    expect(
      (await fetch(new URL("/_proxy/answers/start", baseUrl), { method: "POST" })).status
    ).toBe(204);
    let previous: { page: Page; key: string; release: () => void } | undefined;
    const offline = [];
    await stopProcess("a");
    for (const target of ["b", "a"] as const) {
      const api = target === "a" ? "b" : "a";
      if (target === "a") {
        await stopProcess("b");
        await startProcess("a");
        await setDocumentDeleteFlag("a", "on");
        if (generationControl) await setSafeDeleteSwitches("a", { generation_check_off: true });
      }
      const context = await splitContext(browser, target, target);
      contexts.push(context);
      const page = await context.newPage();
      const sockets = watchDocumentSockets(page, document.id);
      if (target === "b") {
        const held = await outage(page, `**${editsPath}`, "POST");
        const key = await seedQueuedWrite(page, editsPath, editBatch(queued, 0));
        previous = { page, key, release: held.end };
      }
      const transport = await documentTransport(page);
      const capability = page
        .waitForRequest(
          async (request) => {
            const advertised = await request.headerValue("Dispatch-Web-Capabilities");
            return (
              new URL(request.url()).pathname === `/api/v1/artifacts/${document.id}/text` &&
              advertised?.split(",").some((token) => token.trim() === "document-delete") === true
            );
          },
          { timeout: expectTimeout }
        )
        .catch(() => undefined);
      const writable = await expectDocumentSocket(
        document,
        sockets,
        target,
        target,
        `${builds[target]} serving alone`,
        () => page.goto(document.path),
        [target]
      );
      expect(writable, `${builds[target]}'s count-0 page serving alone can stage edits`).toBe(true);
      const entry = entryChunkOf(webDistOf(target));
      await expect(page.locator('head > script[type="module"][src^="/assets/"]')).toHaveAttribute(
        "src",
        entry
      );
      expect(
        await capability,
        `${builds[target]}'s page sent the document-delete capability`
      ).toBeDefined();
      await expect(documentEditor(page)).toContainText(document.shows);
      await expect(connectedDot(page)).toHaveText("connected");
      await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
      transport.hold();
      await transport.sever();
      await context.setOffline(true);
      const typed = `Offline typing from ${target.toUpperCase()}`;
      const rows = await typedRows(page, document.id, typed);
      expect(
        await checkedStoredText(document, "before the restore"),
        `Dispatch had not stored ${target}'s offline typing`
      ).not.toContain(typed);
      offline.push({ api, context, page, rows, sockets, target, transport, typed } as const);
    }
    expect(
      await readCapturedEdits(editsPath),
      "the queued batch did not reach the server before restore"
    ).toEqual({ answers: [], waiting: [] });
    await deleteWrittenDocument(onA, document.id);
    await restoreWrittenDocument(onA, document.id);
    await startProcess("b");
    await expectRestoreEventOfPreviousPage(browser, issue, name);

    const attempts = async (target: DispatchProcess) =>
      (await socketsProxied()).filter(
        ({ path, upstream }) => upstream === target && path.startsWith(`/ws/doc/${document.id}?`)
      ).length;
    const before = { a: await attempts("a"), b: await attempts("b") };
    if (previous === undefined) throw new Error("the previous page has no queued batch");
    const key = previous.key;
    const reply = previous.page
      .waitForResponse(
        (response) => {
          const request = response.request();
          return (
            request.method() === "POST" &&
            new URL(request.url()).pathname === editsPath &&
            request.headers()["idempotency-key"] === key &&
            (request.postData() ?? "").includes(queued)
          );
        },
        { timeout: 30_000 }
      )
      .catch(() => undefined);
    previous.release();
    const reconnected = [];
    for (const tab of offline) {
      const { api, context, target, transport } = tab;
      await pinContext(context, target, api);
      const writable = await expectPageReconnect(document, transport, target, api, async () => {
        await context.setOffline(false);
        await transport.release();
      });
      reconnected.push({ ...tab, writable });
    }
    const answer = await reply;
    if (answer === undefined) unknown("the previous page's queued count-0 batch did not answer");
    const { attribution, request: captured } = await matchProxyResponse(
      answer,
      (await readCapturedEdits(editsPath)).answers,
      { method: "POST", process: "a" }
    );
    if (attribution === null) {
      unknown("the previous page's queued count-0 batch had no valid proxy attribution");
    }
    expect(captured, "the proxy captured the seeded batch's answer from Dispatch A").toMatchObject({
      upstream: "a",
    });
    note("captured count-0 batch", JSON.stringify({ key, answer: captured }));
    const stored = await checkedStoredText(document, "after the queued batch answered");
    expect(stored, "doc_updates holds no stale write").toBe(originalText);
    expect(captured).toMatchObject({
      status: 409,
      text: expect.stringContaining("DOCUMENT_DELETED_SINCE_READ"),
    });
    for (const { api, page, rows, typed, writable } of reconnected) {
      await expect
        .poll(() => attempts(api), {
          message: `${typed}'s page attempted to reconnect to Dispatch ${api.toUpperCase()}`,
        })
        .toBeGreaterThan(before[api]);
      await expect(connectedDot(page)).toHaveText("connected");
      const present = await storedRows(page, document.id);
      if (!writable) {
        expect(present, "the read-only page keeps the original saved row keys and bytes").toEqual(
          expect.arrayContaining(
            rows.map(({ artifactId, clientId, seq, update }) =>
              expect.objectContaining({ artifactId, clientId, seq, update })
            )
          )
        );
        await expectTypingRefused(page, document, `Read-only reconnect from ${api.toUpperCase()}`);
      }
      await checkedStoredDocument(document, "after the page reconnected", (doc, text) => {
        expect(text, "doc_updates holds no stale write").toBe(originalText);
        const inPostgres = updateMembership(doc);
        for (const row of rows) {
          const stored = inPostgres(Uint8Array.from(row.update));
          expect(
            { held: hasSavedEdit(present, row) || stored, page: typed, row: rowName(row) },
            "the page's saved edit bytes are in IndexedDB or doc_updates"
          ).toMatchObject({ held: true });
          expect(stored, "doc_updates holds no stale write").toBe(false);
        }
      });
    }
  } finally {
    for (const context of contexts) await context.close();
    await restoreProcesses();
    await fetch(new URL("/_proxy/answers/stop", baseUrl), { method: "POST" });
    if (generationControl) await setSafeDeleteSwitches("a", {});
    await setDocumentDeleteFlag("a", "off");
  }
}
