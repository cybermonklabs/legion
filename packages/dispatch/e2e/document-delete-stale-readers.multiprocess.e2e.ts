/**
 * A process that slept through a document's removal, and whose room of that document is sent what
 * a person typed after the removal, answers every reader of the document there as removed: a page
 * that opens the document's address on that process, and a read of the document's text or blocks
 * there, each meet the document gone and show none of those keystrokes. Nothing stores them or
 * acknowledges them, so the person's page keeps them for the person to copy or discard.
 *
 * Alice's page is pinned to Dispatch A, and A's appends of the document's browser updates are held
 * for HOLD_MS (`/_test/hold-persistence`). A is stopped (SIGSTOP) while the removal runs on B and
 * alice types into her editor, which sends what she types to A's room. When A runs again, its room
 * is the instance it loaded before the removal, and A reads two things in an order nothing fixes:
 * the keystrokes on alice's socket, which the room takes and the hold keeps from the store, and
 * the removal's announcement, on which A closes the room. So how much of what alice typed A's room
 * takes before it closes is a race, from all of it to none, and no row holds any outcome of it.
 * These are no tests of that race: every reader here reads the document's row first and answers
 * 404 before it reaches a room, and the removal deleted the row, so what each reader answers does
 * not depend on what A's room took. Each row drives one reader on A from the moment A runs again,
 * and reads what that reader showed and answered, that A closed its room, and that alice's page
 * kept what she typed.
 *
 * The race these rows do not cover, and why. A's room can take keystrokes typed after the
 * removal only when they reach A after the removal commits while A is stopped, and how much of
 * them it takes is a race with the removal's announcement, from all of it to none. No test hook
 * makes that deterministic: the hold holds an append a room makes on its own, and a settlement's
 * flush of the room stores the room's keystrokes in its own transaction, within the settle delay,
 * so typing while A runs, before the removal, makes the document hold writing, and its removal is
 * refused 409 ARTIFACT_NOT_UNTOUCHED. This is production's behaviour today, not something this
 * release adds: the release before closes its room on the removal's announcement and refuses the
 * room's later appends at its gate in the same way. The readers' answers do not depend on that
 * race, since each read reads the document's row first.
 *
 * It runs in two-process mode (`bun run e2e:multiprocess`), as every `*.multiprocess.e2e.ts`
 * does (e2e/playwright.config.ts).
 *
 * @stack real two Dispatch processes, one stopped with SIGSTOP while the other removes the
 * document, and the stopped one's held appends (`/_test/hold-persistence`), so a room that
 * outlived the removal can serve its readers there
 */
import { setTimeout as sleep } from "node:timers/promises";

import type { RoomCounters } from "@legion/contracts/dispatch-api";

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

/** How long A holds its appends of the document: from before A stops until well after each row's
 *  reader has started on A, so its room still holds alice's keystrokes when the reader does. */
const HOLD_MS = 10_000;

/** How long after the hold ends A may take to close the outlived room: the close waits for the
 *  room's held append, which the store refuses. */
const CLOSE_MS = 15_000;

/** The document alice has open on A, and the addresses a row reads it at. */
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

/** A room of the document on A that outlived its removal and holds alice's keystrokes. */
interface StaleRoom {
  /** The earliest the hold can end: what A answers before it, A answers while the room holds what
   *  alice typed. */
  readonly heldUntil: number;
  /** How many rooms of the document A had closed before this one, whose close is the next. */
  readonly closesBefore: number;
}

/** Creates an untouched issue document, one made by its title alone, which a person may remove,
 *  and opens it in alice's page on A, connected and editable, once A is quiet. */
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

/** How many rooms of the document A has closed since it started. */
async function roomClosesOnA(open: OpenDocument): Promise<number> {
  const answer = await open.page.request.get(`${open.artifactUrl}/_test/room-counters`, {
    headers: pinnedTo("a"),
  });
  expect(answer.status(), await answer.text()).toBe(200);
  const counters: RoomCounters = await answer.json();
  return counters.room_closes;
}

/** Stops A with its appends of `open` held from before the stop, removes the document on B, and
 *  has alice type TYPED, which her editor takes and sends to A's room; A runs again before this
 *  returns. How much of TYPED A's room takes before A reads the removal is a race (the file's
 *  header). */
async function staleRoomOnA(open: OpenDocument): Promise<StaleRoom> {
  const { artifactUrl, origin, page } = open;
  const closesBefore = await roomClosesOnA(open);
  const editor = documentEditor(page);
  await editor.click();
  // A stopped inside a settlement of the document would hold its lock, and the removal on B below
  // would wait on it until A runs again.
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
    // A does not run, so the page has not heard of the removal: its editor takes these, and sends
    // them to A's room.
    await page.keyboard.type(TYPED, { delay: 40 });
    await expect(editor).toContainText(TYPED);
  } finally {
    await frozen.release();
  }
  expect(removed.status, `alice's removal of the document on B: ${removed.body}`).toBe(204);
  return { closesBefore, heldUntil };
}

/** Waits until A has closed the outlived room, which holds what alice typed only until then. */
async function staleRoomClosed(open: OpenDocument, stale: StaleRoom): Promise<void> {
  await expect
    .poll(() => roomClosesOnA(open), {
      message: "A closed its outlived room",
      timeout: HOLD_MS + CLOSE_MS,
    })
    .toBeGreaterThan(stale.closesBefore);
}

/** Alice's page kept what she typed, which nothing stored or acknowledged, through each server's
 *  answer that the document is gone. The kept-edits panel reads the document's text by id to say
 *  what became of it (`readDocumentAnswer`), so its page, opened with alice's context pinned to A
 *  and then to B, meets A's and then B's 404 ARTIFACT_TEXT_NOT_FOUND, and the store holds every
 *  row of hers after each. The control: Discard, the one way an F0 page removes a kept row,
 *  deletes her entry, and the same read of the store then finds none of her rows, so the read sees
 *  a deletion where one happens. A page of the release before deletes the rows of its own key
 *  form on its server's 404 ARTIFACT_NOT_FOUND, which only that release's server answers; the
 *  saved-edit rows of e2e/cross-build.multiprocess.e2e.ts hold that control. */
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

/** Has every load of `page` watch its document editor from its first script on, and answers a
 *  reading of whether the editor of the page's current load has shown `sought`. The page reads
 *  its editor on every change to its DOM, so a text the editor held only between two readings of
 *  this process is seen too. What it saw is a mark on the page's root, outside the editor. */
async function watchEditorFor(page: Page, sought: string): Promise<() => Promise<boolean>> {
  await page.addInitScript((needle) => {
    new MutationObserver(() => {
      const editor = document.querySelector('[role="textbox"][aria-label="Document editor"]');
      if (editor?.textContent?.includes(needle)) {
        document.documentElement.dataset.editorShowedSought = "true";
      }
    }).observe(document, { characterData: true, childList: true, subtree: true });
  }, sought);
  return () => page.evaluate(() => document.documentElement.dataset.editorShowedSought === "true");
}

/** What a read of the document on a process answers: its text, or its blocks. */
type DocumentPart = "text" | "blocks";

/** One read of a part of the document on A: its status and code, whether its body held TYPED, and
 *  when it answered. */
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

/** Reads `part` of the document on A for as long as A's outlived room is open, since a read could
 *  take from that room at any moment of that time, and nothing marks such a moment, and answers
 *  the reads once A has closed the room. Each row reads one part, so no read of the other part has
 *  met the room before that part's first. */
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
    // A quarter second between two reads while the room is open: a sampling interval.
    if (closes === stale.closesBefore) await sleep(250);
  }
  expect(closes, "A closed its outlived room").toBeGreaterThan(stale.closesBefore);
  return reads;
}

// SLOW(>=2s): two pages mount the live editor around a stop of Dispatch A, and the row waits for
// A's hold of its appends to end and its room of the removed document to close.
test("a page that opens the document's address on A as A runs again after sleeping through its removal meets the document gone and is never shown what was typed into A's room", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const open = await openOnA(browser);
  // Signed in before A stops, so the page asks A for the document as soon as A runs again.
  const bob = await pinnedUser(browser, "bob", "a");
  const stale = await staleRoomOnA(open);

  const page = await bob.newPage();
  const showedTyped = await watchEditorFor(page, TYPED);
  await page.goto(open.path);
  expect(Date.now(), "A answered the page while its room held").toBeLessThan(stale.heldUntil);
  await expect(page.getByText(`No artifact ${open.slug} on ${open.issue}.`)).toBeVisible();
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
  // on A until A's hold of its appends has ended and its room of the removed document has closed.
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
