/** @stack real two Dispatch processes, one stopped with SIGSTOP while the other removes the
 * document, and the stopped one's held appends (`/_test/hold-persistence`), so a room that
 * outlived the removal can serve its readers there
 */
import { setTimeout as sleep } from "node:timers/promises";

import type { RoomCounters } from "@legion/contracts";

import { baseUrl, createIssue, createIssueArtifact, createProject, userHeaders } from "./api";
import {
  awaitQuiet,
  freezeDispatchAWithoutOwnerLock,
  pinnedUser,
} from "./document-delete-processes";
import { connectedDot, documentEditor } from "./editor";
import {
  dispatchProcesses,
  pinnedTo,
  processPinCookie,
  responseAttributionHeader,
} from "./harness-processes";
import {
  answerOf,
  keptEditEntry,
  keptEditsPanel,
  missingRows,
  openKeptEditsFromInbox,
  rowsStay,
  storedRows,
} from "./kept-edits";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";

const TYPED = "Typed while A was stopped.";

const HOLD_MS = 10_000;

const RELEASE_MS = 1;

const CLOSE_MS = 15_000;

interface OpenDocument {
  readonly alice: BrowserContext;
  readonly page: Page;
  readonly id: string;
  readonly issue: string;
  readonly slug: string;
  readonly path: string;
  readonly origin: string;
  readonly artifactUrl: string;
}

interface StaleRoom {
  readonly heldUntil: number;
  readonly closesBefore: number;
  readonly release: () => Promise<void>;
}

async function openOnA(browser: Browser): Promise<OpenDocument> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare notes" });
  const { id, slug } = spare.artifact;
  const alice = await pinnedUser(browser, "alice", "a");
  const page = await alice.newPage();
  const path = `/issues/${issue.key}/artifacts/${slug}`;
  await page.goto(path);
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  await expect(connectedDot(page)).toBeVisible();
  const origin = new URL(page.url()).origin;
  const artifactUrl = `${origin}/api/v1/artifacts/${id}`;
  await awaitQuiet(page, `${artifactUrl}/text`);
  return { alice, artifactUrl, id, issue: issue.key, origin, page, path, slug };
}

async function roomClosesOnA(open: OpenDocument): Promise<number> {
  const answer = await open.page.request.get(`${open.artifactUrl}/_test/room-counters`, {
    headers: pinnedTo("a"),
  });
  expect(answer.status(), await answer.text()).toBe(200);
  const counters: RoomCounters = await answer.json();
  return counters.room_closes;
}

async function staleRoomOnA(open: OpenDocument): Promise<StaleRoom> {
  const { artifactUrl, origin, page } = open;
  const closesBefore = await roomClosesOnA(open);
  const editor = documentEditor(page);
  await editor.click();
  await awaitQuiet(page, `${artifactUrl}/text`);
  const holding = Date.now();
  const held = await page.request.post(`${artifactUrl}/_test/hold-persistence`, {
    data: { duration: `${HOLD_MS}ms` },
    headers: { "Content-Type": "application/json", Origin: origin, ...pinnedTo("a") },
  });
  expect(held.status(), await held.text()).toBe(204);
  const heldUntil = holding + HOLD_MS;
  const frozen = await freezeDispatchAWithoutOwnerLock(open.issue);
  let removed = { body: "", status: 0 };
  try {
    const answer = await page.request.delete(artifactUrl, {
      headers: { Origin: origin, ...pinnedTo("b") },
    });
    removed = { body: await answer.text(), status: answer.status() };
    await page.keyboard.type(TYPED, { delay: 40 });
    await expect(editor).toContainText(TYPED);
  } finally {
    await frozen.release();
  }
  expect(removed.status, `alice's removal of the document on B: ${removed.body}`).toBe(204);
  const release = async (): Promise<void> => {
    const released = await page.request.post(`${artifactUrl}/_test/hold-persistence`, {
      data: { duration: `${RELEASE_MS}ms` },
      headers: { "Content-Type": "application/json", Origin: origin, ...pinnedTo("a") },
    });
    expect(released.status(), await released.text()).toBe(204);
  };
  return { closesBefore, heldUntil, release };
}

async function staleRoomClosed(open: OpenDocument, stale: StaleRoom): Promise<void> {
  await expect
    .poll(() => roomClosesOnA(open), {
      message: "A closed its outlived room",
      timeout: HOLD_MS + CLOSE_MS,
    })
    .toBeGreaterThan(stale.closesBefore);
}

async function typingKept(open: OpenDocument): Promise<void> {
  const { alice, id, page } = open;
  const rows = await storedRows(page, id);
  expect(rows.length, "the rows alice's page saved of what she typed").toBeGreaterThan(0);
  for (const target of dispatchProcesses) {
    await alice.addCookies([{ name: processPinCookie, url: baseUrl, value: target }]);
    const answered = page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === `/api/v1/artifacts/${id}/text`
    );
    const panel = await openKeptEditsFromInbox(page, id);
    const answer = await answered;
    expect(
      {
        code: (await answerOf(answer)).code,
        process: JSON.parse(answer.headers()[responseAttributionHeader.toLowerCase()] ?? "{}")
          .process,
      },
      `the kept-edits panel's read of the document on ${target.toUpperCase()}`
    ).toEqual({ code: "404 ARTIFACT_TEXT_NOT_FOUND", process: target });
    await expect(keptEditEntry(panel, TYPED)).toBeVisible();
    await rowsStay(
      page,
      id,
      rows,
      `alice's rows after ${target.toUpperCase()} answered that the document is gone`
    );
  }
  const panel = keptEditsPanel(page);
  await keptEditEntry(panel, TYPED).getByRole("button", { name: "Discard" }).click();
  await expect(keptEditEntry(panel, TYPED)).toHaveCount(0);
  await expect
    .poll(() => missingRows(page, id, rows), {
      message: "Discard deleted alice's rows, and the store read finds none of them",
    })
    .toHaveLength(rows.length);
}

async function watchEditorFor(page: Page, sought: string): Promise<() => Promise<boolean>> {
  await page.addInitScript((needle) => {
    document.documentElement.dataset.editorShowedSought = "true";
    new MutationObserver(() => {
      const editor = document.querySelector('[role="textbox"][aria-label="Document editor"]');
      if (editor?.textContent?.includes(needle)) {
        document.documentElement.dataset.editorShowedSought = "true";
      }
    }).observe(document, { characterData: true, childList: true, subtree: true });
  }, sought);
  return () => page.evaluate(() => document.documentElement.dataset.editorShowedSought === "true");
}

type DocumentPart = "text" | "blocks";

interface DocumentRead {
  readonly at: number;
  readonly answer: string;
  readonly showedTyped: boolean;
}

async function readDocumentOnA(open: OpenDocument, part: DocumentPart): Promise<DocumentRead> {
  const answer = await fetch(new URL(`/api/v1/artifacts/${open.id}/${part}`, baseUrl), {
    headers: { ...(await userHeaders("alice", "a")), ...pinnedTo("a") },
  });
  const body = await answer.clone().text();
  return {
    answer: (await answerOf({ json: () => answer.json(), status: () => answer.status })).code,
    at: Date.now(),
    showedTyped: body.includes(TYPED),
  };
}

async function readsOnAUntilStaleRoomCloses(
  open: OpenDocument,
  stale: StaleRoom,
  part: DocumentPart
): Promise<DocumentRead[]> {
  const reads: DocumentRead[] = [];
  let closes = stale.closesBefore;
  while (closes === stale.closesBefore && Date.now() < stale.heldUntil + CLOSE_MS) {
    reads.push(await readDocumentOnA(open, part));
    closes = await roomClosesOnA(open);
    if (reads.length === 1) {
      expect(closes, "A's outlived room was open when A answered the first read").toBe(
        stale.closesBefore
      );
      await stale.release();
    }
    if (closes === stale.closesBefore) await sleep(250);
  }
  expect(closes, "A closed its outlived room").toBeGreaterThan(stale.closesBefore);
  return reads;
}

// SLOW(>=2s): two pages mount the live editor around a stop of Dispatch A, and the row waits for
test("a page that opens the document's address on A as A runs again after sleeping through its removal meets the document gone and is never shown what was typed into A's room", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const open = await openOnA(browser);
  const bob = await pinnedUser(browser, "bob", "a");
  const stale = await staleRoomOnA(open);

  const page = await bob.newPage();
  const showedTyped = await watchEditorFor(page, TYPED);
  await page.goto(open.path);
  expect(Date.now(), "A answered the page while its room held").toBeLessThan(stale.heldUntil);
  await expect(page.getByText(`No artifact ${open.slug} on ${open.issue}.`)).toBeVisible();
  expect(await roomClosesOnA(open), "A's outlived room was open when A answered the page").toBe(
    stale.closesBefore
  );
  await stale.release();
  await staleRoomClosed(open, stale);
  expect
    .soft(await showedTyped(), "the page showed a keystroke typed into A's outlived room")
    .toBe(false);
  await expect(documentEditor(page)).toHaveCount(0);
  await typingKept(open);
  await bob.close();
  await open.alice.close();
});

for (const [part, code] of [
  ["text", "404 ARTIFACT_TEXT_NOT_FOUND"],
  ["blocks", "404 ARTIFACT_NOT_FOUND"],
] as const) {
  // SLOW(>=2s): the live editor mounts around a stop of Dispatch A, and the row reads the document
  test(`reads of the ${part} on A as A runs again after sleeping through its removal answer that the document is gone and show none of what was typed into A's room`, async ({
    browser,
  }) => {
    const open = await openOnA(browser);
    const stale = await staleRoomOnA(open);

    const reads = await readsOnAUntilStaleRoomCloses(open, stale, part);
    expect(reads[0]?.at, "A answered the first read while its room held").toBeLessThan(
      stale.heldUntil
    );
    expect
      .soft([...new Set(reads.map((each) => each.answer))], `the answers of A to the ${part} read`)
      .toEqual([code]);
    expect
      .soft(reads.filter((each) => each.showedTyped).length, "reads that showed the keystrokes")
      .toBe(0);
    await typingKept(open);
    await open.alice.close();
  });
}
