/**
 * A room instance that outlived its document's delete and restore holds what a person typed while
 * the document was deleted, and no reader of its process takes anything from it: a page that
 * loads the document on that process, a live write there, and a read of the document's text or
 * blocks there each show and store none of those keystrokes.
 *
 * Alice's page is pinned to Dispatch A, and A's appends of the document's browser updates are held
 * for HOLD_MS (`/_test/hold-persistence`). A is stopped (SIGSTOP) while the delete and the restore
 * run on B and alice types into her editor, which sends what she types to A's room. When A runs
 * again, its room is the instance it loaded before the delete: it takes what she typed and relays
 * it to the other page in the room, and the hold keeps it from the append gate, whose refusal
 * closes the room. So while the hold lasts, and until something closes it, A holds a room of the
 * restored document that holds keystrokes the document never had. Each row drives one reader on
 * A in that time, and reads what that reader showed and stored once A has closed the room.
 *
 * It runs in two-process mode (`bun run e2e:multiprocess`), as every `*.multiprocess.e2e.ts`
 * does (e2e/playwright.config.ts).
 *
 * @stack real two Dispatch processes, one stopped with SIGSTOP while the other deletes and
 * restores the document, and the stopped one's held appends (`/_test/hold-persistence`), so a room
 * that outlived the delete and the restore serves its readers there
 */
import { setTimeout as sleep } from "node:timers/promises";

import type { RoomCounters } from "@legion/contracts";

import {
  answerAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifactBlocks,
  getArtifactText,
  getAsk,
  listIssueAsks,
} from "./api";
import {
  awaitOpeningWriteSettled,
  pidOfDispatchA,
  pinnedUser,
  storedText,
} from "./document-delete-processes";
import { connectedDot, documentEditor } from "./editor";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";

const TEXT = "The launch goes out on Monday.";
const TYPED = " Typed while A was stopped.";

/** How long A holds its appends of the document: from before A stops until well after each row's
 *  reader has started on A, so its room still holds alice's keystrokes when the reader does. */
const HOLD_MS = 10_000;

/** How long after the hold ends A may take to close the outlived room: the close waits for the
 *  room's held append, which the gate refuses. */
const CLOSE_MS = 15_000;

/** The longest delay between two tries of the page's document provider: `@hocuspocus/provider`'s
 *  default `maxDelay`, which the page does not change (`features/doc/connection.ts` sets only
 *  `initialDelay`). A page whose sockets A refused while its outlived room was open tries again
 *  at most this long after the room closes. */
const PROVIDER_MAX_RETRY_MS = 30_000;

/** How long a page takes to show its document once a socket of it is admitted. */
const EDITOR_LOAD_MS = 15_000;

/** The document alice has open on A, and the addresses a row reads it at. */
interface OpenDocument {
  readonly alice: BrowserContext;
  readonly page: Page;
  readonly id: string;
  readonly issue: string;
  readonly path: string;
  readonly origin: string;
  readonly artifactUrl: string;
  readonly textUrl: string;
  /** The token B answered before alice's editor opened the document. */
  readonly created: string | undefined;
}

/** A room of the document on A that outlived its delete and restore and holds alice's keystrokes. */
interface StaleRoom {
  /** The earliest the hold can end: what A answers before it, A answers while the room holds what
   *  alice typed. */
  readonly heldUntil: number;
  /** How many rooms of the document A had closed before this one, whose close is the next. */
  readonly closesBefore: number;
}

/** Creates an issue's document of `content` and opens it in alice's page on A, connected, once the
 *  update her editor makes on its own as it first opens the document - an id for each heading,
 *  which changes the document's token and none of its text (`openSpecAndAwaitHeadingIds`) - is
 *  stored and the stored text owes no settlement (`awaitOpeningWriteSettled`). Every read a row
 *  compares then comes after that update. */
async function openOnA(browser: Browser, content: string): Promise<OpenDocument> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const notes = await createIssueArtifact(issue.key, { content, name: "Launch notes" });
  const { id } = notes.artifact;
  const created = (await getArtifactText(id, { process: "b" })).token;
  const alice = await pinnedUser(browser, "alice", "a");
  const page = await alice.newPage();
  const path = `/issues/${issue.key}/artifacts/${notes.artifact.slug}`;
  await page.goto(path);
  await expect(documentEditor(page)).toContainText(TEXT);
  await expect(connectedDot(page)).toBeVisible();
  const origin = new URL(page.url()).origin;
  const artifactUrl = `${origin}/api/v1/artifacts/${id}`;
  const textUrl = `${artifactUrl}/text`;
  await awaitOpeningWriteSettled(page, id, textUrl, created);
  return {
    alice,
    artifactUrl,
    created,
    id,
    issue: issue.key,
    origin,
    page,
    path,
    textUrl,
  };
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

/** Leaves on A a room of `open` that outlived a delete and a restore made on B and holds TYPED,
 *  which alice typed after the delete, with A's appends held from before A stopped. A page of
 *  bob's in the room shows TYPED once A has taken it, which is how this knows the room holds it;
 *  that page is closed before this returns, so alice's is the room's one page again. */
async function staleRoomOnA(browser: Browser, open: OpenDocument): Promise<StaleRoom> {
  const { artifactUrl, origin, page } = open;
  const bob = await pinnedUser(browser, "bob", "a");
  const watching = await bob.newPage();
  await watching.goto(open.path);
  await expect(documentEditor(watching)).toContainText(TEXT);
  await expect(connectedDot(watching)).toBeVisible();
  const closesBefore = await roomClosesOnA(open);

  const editor = documentEditor(page);
  await editor.getByText(TEXT).click();
  await page.keyboard.press("End");
  // A stopped inside a settlement of the document would hold its lock, and the delete on B below
  // would wait on it until A runs again.
  await awaitOpeningWriteSettled(page, open.id, open.textUrl, open.created);
  const holding = Date.now();
  const held = await page.request.post(`${artifactUrl}/_test/hold-persistence`, {
    data: { duration: `${HOLD_MS}ms` },
    headers: { "Content-Type": "application/json", Origin: origin, ...pinnedTo("a") },
  });
  expect(held.status(), await held.text()).toBe(204);
  const heldUntil = holding + HOLD_MS;
  const dispatchA = pidOfDispatchA();
  process.kill(dispatchA, "SIGSTOP");
  let restored = 0;
  try {
    const removed = await page.request.delete(artifactUrl, {
      headers: { Origin: origin, ...pinnedTo("b") },
    });
    expect(removed.status()).toBe(204);
    // A does not run, so the page has not heard of the delete: its editor takes these, and sends
    // them to A's room.
    await page.keyboard.type(TYPED, { delay: 40 });
    await expect(editor).toContainText(TYPED.trim());
    const answer = await page.request.post(`${artifactUrl}/restores`, {
      data: {},
      headers: { "Content-Type": "application/json", Origin: origin, ...pinnedTo("b") },
    });
    restored = answer.status();
  } finally {
    process.kill(dispatchA, "SIGCONT");
  }
  expect(restored).toBe(200);

  await expect(documentEditor(watching)).toContainText(TYPED.trim());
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

/** When the server first answered a socket `page` opens to the document `id` - with a frame, or
 *  by closing it - or null before it has. */
function firstDocumentSocketAnswer(page: Page, id: string): () => number | null {
  let answeredAt: number | null = null;
  const answered = () => {
    answeredAt ??= Date.now();
  };
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== `/ws/doc/${id}`) return;
    socket.on("framereceived", answered);
    socket.on("close", answered);
  });
  return () => answeredAt;
}

/** What a read of the document on a process answers: its text, or its blocks - each block's id,
 *  type, span of the markdown and token, which is its content's. */
type DocumentPart = "text" | "blocks";

/** One read of a part of the document on a process: what it answered, and when. */
interface DocumentRead {
  readonly at: number;
  readonly answer: string;
}

async function readDocumentOn(
  open: OpenDocument,
  target: DispatchProcess,
  part: DocumentPart
): Promise<DocumentRead> {
  const answer =
    part === "text"
      ? (await getArtifactText(open.id, { process: target })).markdown
      : JSON.stringify(
          (await getArtifactBlocks(open.id, { process: target })).map(
            ({ from, id, to, token, type }) => ({ from, id, to, token, type })
          )
        );
  return { answer, at: Date.now() };
}

/** Reads `part` of the document on A for as long as A's outlived room is open, since a read could
 *  take from that room at any moment of that time, and nothing marks such a moment, and answers
 *  the reads once A has closed the room. A read on A reaches the room through the one door to a
 *  room, which closes it as stale, and a read after that meets it closed or not at all, so each
 *  row reads one part: no read of the other part has closed the room before that part's first. */
async function readsOnAUntilStaleRoomCloses(
  open: OpenDocument,
  stale: StaleRoom,
  part: DocumentPart
): Promise<DocumentRead[]> {
  const reads: DocumentRead[] = [];
  let closes = stale.closesBefore;
  while (closes === stale.closesBefore && Date.now() < stale.heldUntil + CLOSE_MS) {
    reads.push(await readDocumentOn(open, "a", part));
    closes = await roomClosesOnA(open);
    // A quarter second between two reads while the room is open: a sampling interval.
    if (closes === stale.closesBefore) await sleep(250);
  }
  expect(closes, "A closed its outlived room").toBeGreaterThan(stale.closesBefore);
  return reads;
}

// SLOW(>=2s): three pages mount the live editor around a stop of Dispatch A, and the row waits for
// A's hold of its appends to end, its outlived room to close and the page's provider to try again.
test("a page that loads the document on A while A holds a room that outlived its delete and restore is never shown what was typed into that room", async ({
  browser,
}) => {
  // The hold, the room's close and the provider's longest retry delay, each waited for in turn,
  // come to more than the suite's minute.
  test.setTimeout(120_000);
  const open = await openOnA(browser, `# Launch notes\n\n${TEXT}\n`);
  // Signed in before A stops, so the page asks A for the document as soon as A runs again.
  const bob = await pinnedUser(browser, "bob", "a");
  const stale = await staleRoomOnA(browser, open);

  const page = await bob.newPage();
  const showedTyped = await watchEditorFor(page, TYPED.trim());
  const answeredAt = firstDocumentSocketAnswer(page, open.id);
  await page.goto(open.path);
  await expect.poll(answeredAt, "A's answer to the page's document socket").not.toBeNull();
  expect(answeredAt(), "A answered the page's socket while its room held").toBeLessThan(
    stale.heldUntil
  );
  // A refuses each socket of the page (4412) while its outlived room is open, and the provider
  // tries again with its own backoff, so the page shows the document only once A has closed that
  // room and the provider's next try has come. The editor was watched from the page's first
  // script, so nothing it showed meanwhile escapes the check below.
  await staleRoomClosed(open, stale);
  const editor = documentEditor(page);
  await expect(editor).toContainText(TEXT, { timeout: PROVIDER_MAX_RETRY_MS + EDITOR_LOAD_MS });
  const bobTyped = " Bob typed after the restore.";
  await editor.getByText(TEXT).click();
  await page.keyboard.press("End");
  await page.keyboard.type(bobTyped, { delay: 20 });

  // B holds no room of the document, so what it reads is what the store holds.
  await expect.poll(() => storedText(page, open.textUrl, "b")).toContain(bobTyped.trim());
  expect
    .soft(await storedText(page, open.textUrl, "b"), "the stored text")
    .toBe(`# Launch notes\n\n${TEXT}${bobTyped}\n`);
  expect
    .soft(await showedTyped(), "the page showed a keystroke typed into A's outlived room")
    .toBe(false);
  await page.reload();
  await expect(documentEditor(page)).toContainText(bobTyped.trim());
  await expect.soft(documentEditor(page)).not.toContainText(TYPED.trim());
  await bob.close();
  await open.alice.close();
});

// SLOW(>=2s): the live editor mounts three times around a stop of Dispatch A, and the row waits for
// A's hold of its appends to end and its outlived room to close.
test("a live write on A while A holds a room that outlived its delete and restore stores none of what was typed into that room", async ({
  browser,
}) => {
  const open = await openOnA(
    browser,
    `# Launch notes\n\n${TEXT}\n\n:::ask{#store urgency="med" multiple="false"}\nWhich store keeps the records?\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n`
  );
  const stale = await staleRoomOnA(browser, open);

  const asks = await listIssueAsks(open.issue, { process: "b" });
  const ask = asks.find((each) => each.block_id === "store");
  if (ask === undefined) throw new Error("the document's ask block `store` has no ask");
  expect(ask.state, "the document's ask after the restore").toBe("open");
  const read = await getAsk(ask.id, { process: "a" });
  // The answer is a live write of the document's ask block, which A makes while its room holds
  // alice's keystrokes.
  await answerAsk(
    ask.id,
    { expected_edited_at: read.ask.edited_at, selected: ["Postgres"], text: "We keep Postgres." },
    { process: "a" }
  );
  expect(Date.now(), "A answered the write while its room held").toBeLessThan(stale.heldUntil);

  await staleRoomClosed(open, stale);
  // Where B's settlement of the restore read the document before the answer, the answer is owed a
  // settlement that only the next load of the room arms: A's own settlement of it met the outlived
  // room and ended on its refusal, and the resumption arms only a pending row a minute old. Alice's
  // provider makes that load at its next try, which its backoff after the sockets A refused while
  // the room was open can put more than a poll's wait past the close, so her page loads it now.
  await open.page.reload();
  await expect(connectedDot(open.page)).toBeVisible();
  // B holds no room of the document, so what it reads is what the store holds.
  await expect.poll(() => storedText(open.page, open.textUrl, "b")).toContain('state="answered"');
  expect(
    await storedText(open.page, open.textUrl, "b"),
    "the stored text, the answered ask's write in it"
  ).not.toContain(TYPED.trim());
  await open.alice.close();
});

// SLOW(>=2s): the live editor mounts twice around a stop of Dispatch A, and the row reads the
// document's text on A until A's hold of its appends has ended and its outlived room has closed.
test("reads of the text on A while A holds a room that outlived its delete and restore show none of what was typed into that room", async ({
  browser,
}) => {
  const open = await openOnA(browser, `# Launch notes\n\n${TEXT}\n`);
  // B holds no room of the document, so what it reads is what the store holds.
  const stored = await readDocumentOn(open, "b", "text");
  const stale = await staleRoomOnA(browser, open);

  const reads = await readsOnAUntilStaleRoomCloses(open, stale, "text");
  expect(reads[0]?.at, "A answered the first read while its room held").toBeLessThan(
    stale.heldUntil
  );
  expect
    .soft([...new Set(reads.map((each) => each.answer))], "the texts A answered")
    .toEqual([stored.answer]);
  await open.alice.close();
});

// SLOW(>=2s): the live editor mounts twice around a stop of Dispatch A, and the row reads the
// document's blocks on A until A's hold of its appends has ended and its outlived room has closed.
test("reads of the blocks on A while A holds a room that outlived its delete and restore show none of what was typed into that room", async ({
  browser,
}) => {
  const open = await openOnA(browser, `# Launch notes\n\n${TEXT}\n`);
  // B holds no room of the document, so what it reads is what the store holds.
  const stored = await readDocumentOn(open, "b", "blocks");
  const stale = await staleRoomOnA(browser, open);

  const reads = await readsOnAUntilStaleRoomCloses(open, stale, "blocks");
  expect(reads[0]?.at, "A answered the first read while its room held").toBeLessThan(
    stale.heldUntil
  );
  expect
    .soft([...new Set(reads.map((each) => each.answer))], "the blocks A answered")
    .toEqual([stored.answer]);
  await open.alice.close();
});
