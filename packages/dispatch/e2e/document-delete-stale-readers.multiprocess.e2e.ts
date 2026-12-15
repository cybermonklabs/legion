/**
 * A room instance that outlived its document's removal holds what a person typed after the
 * removal, and no reader of its process takes anything from it: a page that opens the document's
 * address on that process, and a read of the document's text or blocks there, each meet the
 * document gone and show none of those keystrokes.
 *
 * Alice's page is pinned to Dispatch A, and A's appends of the document's browser updates are held
 * for HOLD_MS (`/_test/hold-persistence`). A is stopped (SIGSTOP) while the removal runs on B and
 * alice types into her editor, which sends what she types to A's room. When A runs again, its room
 * is the instance it loaded before the removal: it takes what she typed and relays it to the other
 * page in the room, and the hold keeps it from the store, whose refusal closes the room. So while
 * the hold lasts, and until something closes it, A holds a room of the removed document that holds
 * keystrokes the document never had. Each row drives one reader on A in that time, and reads what
 * that reader showed and answered.
 *
 * It runs in two-process mode (`bun run e2e:multiprocess`), as every `*.multiprocess.e2e.ts`
 * does (e2e/playwright.config.ts).
 *
 * @stack real two Dispatch processes, one stopped with SIGSTOP while the other removes the
 * document, and the stopped one's held appends (`/_test/hold-persistence`), so a room that
 * outlived the removal serves its readers there
 */
import { setTimeout as sleep } from "node:timers/promises";

import type { RoomCounters } from "@legion/contracts";

import { baseUrl, createIssue, createIssueArtifact, createProject, userHeaders } from "./api";
import { awaitQuiet, pidOfDispatchA, pinnedUser } from "./document-delete-processes";
import { connectedDot, documentEditor } from "./editor";
import { pinnedTo } from "./harness-processes";
import { answerOf } from "./kept-edits";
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

/** Leaves on A a room of `open` that outlived a removal made on B and holds TYPED, which alice
 *  typed after the removal, with A's appends held from before A stopped. A page of bob's in the
 *  room shows TYPED once A has taken it, which is how this knows the room holds it; that page is
 *  closed before this returns, so alice's is the room's one page again. */
async function staleRoomOnA(browser: Browser, open: OpenDocument): Promise<StaleRoom> {
  const { artifactUrl, origin, page } = open;
  const bob = await pinnedUser(browser, "bob", "a");
  const watching = await bob.newPage();
  await watching.goto(open.path);
  await expect(documentEditor(watching)).toBeAttached();
  await expect(connectedDot(watching)).toBeVisible();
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
  const dispatchA = pidOfDispatchA();
  process.kill(dispatchA, "SIGSTOP");
  let removed = 0;
  try {
    const answer = await page.request.delete(artifactUrl, {
      headers: { Origin: origin, ...pinnedTo("b") },
    });
    removed = answer.status();
    // A does not run, so the page has not heard of the removal: its editor takes these, and sends
    // them to A's room.
    await page.keyboard.type(TYPED, { delay: 40 });
    await expect(editor).toContainText(TYPED);
  } finally {
    process.kill(dispatchA, "SIGCONT");
  }
  expect(removed).toBe(204);

  await expect(documentEditor(watching)).toContainText(TYPED);
  expect(Date.now(), "A's room took alice's keystrokes while the hold stood").toBeLessThan(
    heldUntil
  );
  await bob.close();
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

// SLOW(>=2s): three pages mount the live editor around a stop of Dispatch A, and the row waits for
// A's hold of its appends to end and its outlived room to close.
test("a page that opens the document's address on A while A holds a room that outlived its removal meets the document gone and is never shown what was typed into that room", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const open = await openOnA(browser);
  // Signed in before A stops, so the page asks A for the document as soon as A runs again.
  const bob = await pinnedUser(browser, "bob", "a");
  const stale = await staleRoomOnA(browser, open);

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
  await bob.close();
  await open.alice.close();
});

for (const [part, code] of [
  ["text", "404 ARTIFACT_TEXT_NOT_FOUND"],
  ["blocks", "404 ARTIFACT_NOT_FOUND"],
] as const) {
  // SLOW(>=2s): the live editor mounts twice around a stop of Dispatch A, and the row reads the
  // document on A until A's hold of its appends has ended and its outlived room has closed.
  test(`reads of the ${part} on A while A holds a room that outlived its removal answer that the document is gone and show none of what was typed into that room`, async ({
    browser,
  }) => {
    const open = await openOnA(browser);
    const stale = await staleRoomOnA(browser, open);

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
    await open.alice.close();
  });
}
