/** @stack real case 8 of the check c-rolling-deploy, steps a to t: with every process of this
 *  build, the Legion daemons `legion_settings` names hold a document's first widened content until
 *  each is shown to read it, and each caller is told what holds it in the words it may see. Every
 *  step is one row with a setup of its own (`Case8`, e2e/creation-hold-daemons.ts), so
 *  `-g '8q'` runs a step alone. Step u starts a process of the previous release, so it is the Go
 *  two-build row `TestTheRollingDeploy/case8u`.
 *
 *  The first person, alice, is on D1's project's access list; the second, bob, cannot see D1's
 *  project, and every test client signs in as bob unless a step says otherwise. A line is checked
 *  only after its person typed `- ` in a requirement of a document that holds no widened content
 *  and was declined, and every page assertion after a daemon or row change is made after a re-check
 *  pass that began after the change, read from the pass count, with no reload: where the change
 *  alters what the page was admitted under, once its replaced socket is admitted; where it alters
 *  nothing, on the socket the page had.
 *
 *  It runs only under DISPATCH_E2E_PROCESSES=2 and DISPATCH_E2E_CREATION_HOLD_DAEMONS=1
 *  (e2e/playwright.config.ts), which only //packages/dispatch:e2e_creation_hold_daemons sets. */
import { setTimeout as sleep } from "node:timers/promises";

import {
  DOCUMENT_BUSY_CLOSE_CODE,
  DOCUMENT_BUSY_CLOSE_REASON,
} from "@legion/contracts/dispatch-api-limits";
import type { Locator } from "@playwright/test";

import {
  creationHoldWords,
  type HoldingState,
  heldEditWords,
} from "../web/src/features/doc/creation-hold-words";
import {
  accessLines,
  admissionWord,
  afterRecheck,
  answer,
  below,
  Case8,
  connectionStatus,
  creationRead,
  D1,
  D2,
  D3,
  type DocumentPage,
  declarationLines,
  editInto,
  type FrameAnswer,
  failHoldRead,
  floorOf,
  held,
  heldIn,
  holdLine,
  holdRecheck,
  LISTED_SEED,
  landingLines,
  lapsed,
  listPastTheEditor,
  N,
  nameDaemon,
  none,
  PERIOD_MS,
  REQUIRED,
  readmitted,
  redoUntilList,
  releaseRecheck,
  seededDocument,
  serverWriters,
  storedDeclaration,
  typedLists,
  typeInBlock,
  typeListMarker,
  undoUntilNoList,
  unnameDaemon,
} from "./creation-hold-daemons";
import { admittedSocket, lastSocket, storedMarkdown } from "./document-checks";
import { documentEditor, placeCaret } from "./editor";
import { keptEditsPanel, openKeptEditsFromInbox } from "./kept-edits";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";

/** A step's time: both processes start again before it and after it (the reset's restore), each
 *  with its build check and boot, beside the step's own pages, renewals and re-checks. */
const STEP_MS = 180_000;

/** The time of 8c and 8q, each of which holds a silence of more than two periods (120 s). */
const SILENCE_STEP_MS = 300_000;

/** The close of a socket whose frame the room could not judge for now. */
const BUSY = { code: DOCUMENT_BUSY_CLOSE_CODE, reason: DOCUMENT_BUSY_CLOSE_REASON };

/** The daemon rows the judging read saw with D1 at N+1 and D2 at N, as a landing line writes them. */
const AT_N_AND_ABOVE = [
  { contract: N + 1, lapsed: false, project: D1 },
  { contract: N, lapsed: false, project: D2 },
];

/** What every answer and frame shown to a caller that cannot see D1's project leaves out while D1
 *  declares below N: its key and its contract. */
const D1_BELOW = [`"${D1}"`, String(N - 1)];

let current: Case8 | undefined;

/** Starts a step: its time, both processes on the step's period and heartbeat, and its projects. */
async function case8(timeout = STEP_MS): Promise<Case8> {
  test.setTimeout(timeout);
  current = await Case8.start();
  return current;
}

test.afterEach(async () => {
  const ending = current;
  current = undefined;
  await ending?.end();
});

/** Types `- ` in the page's requirement and expects the editor to decline it with the line that
 *  `shown` gives, naming none of `withheld`. */
async function declinedWith(
  person: DocumentPage,
  shown: HoldingState,
  withheld: readonly string[] = []
): Promise<void> {
  await typeListMarker(person);
  const line = holdLine(person.page);
  await expect(line).toHaveText(creationHoldWords(shown));
  for (const text of withheld) await expect(line).not.toContainText(text.replaceAll('"', ""));
  await expect(typedLists(person.page), "the editor made no list").toHaveCount(0);
}

/** Types a list of one item, `text`, in the page's requirement and waits until it is stored. */
async function madeList(person: DocumentPage, text: string): Promise<void> {
  await typeInBlock(person, "requirement", `- ${text}`);
  await expect.poll(() => storedMarkdown(person.document.id)).toContain(`- ${text}`);
}

/** Reloads the page and waits until its new socket is admitted and its editor shows the spec. */
async function reloaded(person: DocumentPage): Promise<void> {
  const before = lastSocket(person.transport);
  await person.page.reload();
  person.socket = await admittedSocket(person.transport, before);
  await expect(documentEditor(person.page)).toContainText(REQUIRED);
}

/** The hold a refusal of a test client's frame carries. */
function refusalHeld(answered: FrameAnswer, what: string): unknown {
  expect(answered.refusal, `${what}: ${JSON.stringify(answered)}`).toBeDefined();
  const payload: unknown = JSON.parse(answered.refusal ?? "null");
  expect(payload, what).toMatchObject({ items: expect.any(Array) });
  return typeof payload === "object" && payload !== null && "held" in payload
    ? payload.held
    : undefined;
}

/** Expects `panel` to group a kept edit under `words`, and to say nowhere that the document does
 *  not take its content. */
async function keptUnder(panel: Locator, words: string): Promise<void> {
  await expect(panel.getByRole("heading", { level: 2, name: words })).toBeVisible();
  await expect(panel).not.toContainText("does not take");
}

/** Expects the page to have kept its refused edit with `words`: in the connection's notice, then,
 *  after a reload, in the panel its document page links to, and from the Inbox. */
async function keptWithWords(person: DocumentPage, words: string): Promise<void> {
  await expect(connectionStatus(person.page)).toContainText(words);
  await expect(connectionStatus(person.page)).not.toContainText("does not take");
  await reloaded(person);
  await person.page.getByTestId("kept-edits-link").click();
  await keptUnder(keptEditsPanel(person.page), words);
  await keptUnder(await openKeptEditsFromInbox(person.page, person.document.id), words);
}

/** How many parts of document `id` the store keeps guarded, and those whose read it recorded. */
async function guardedParts(id: string): Promise<string> {
  return await sql(
    `select count(*) || ' ' || count(read_at) from doc_guarded_ranges
       where artifact_id = ${sqlLiteral(id)}`
  );
}

/** The daemon rows of the read the first guarded part of document `id` recorded. */
async function guardedRead(id: string): Promise<unknown> {
  const rows = await sql(
    `select coalesce((select read_rows::text from doc_guarded_ranges
       where artifact_id = ${sqlLiteral(id)} and read_at is not null limit 1), 'null')`
  );
  return JSON.parse(rows);
}

/** Expects document `id` to hold no list of `text` and no read floor. */
async function storedNoList(id: string, text: string): Promise<void> {
  expect(await storedMarkdown(id), `document ${id} stored nothing widened`).not.toContain(text);
  expect(await floorOf(id), `document ${id} keeps no read floor`).toBe("none");
}

// SLOW(>=2s): two processes started again, a page, and every server writer of case 2.
test("8a D1 and D2 named, no request: the line names both, the next edit is stored, every server writer gets the conflict naming both, and no floor is left", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8a the first person's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  const shown = held([none(D1), none(D2)]);

  const alice = await c.open(browser, "alice", "a", document);
  expect(admissionWord(alice.transport, alice.socket)).toEqual(shown);
  await declinedWith(alice, shown);
  await placeCaret(alice.page, "after", "Earlier.");
  await alice.page.keyboard.type(" Then the next edit.");
  await expect.poll(() => storedMarkdown(document.id)).toContain("Earlier. Then the next edit.");
  expect(await floorOf(document.id), "the plain edits left no read floor").toBe("none");

  for (const writer of serverWriters) {
    const run = await writer.run("alice", "a");
    expect(heldIn(run.answer, writer.name), writer.name).toEqual(shown);
    await run.storedNothing();
  }
});

// SLOW(>=2s): two processes started again, a page and a test client that reconnects.
test("8b a document that holds a list takes a list inside its check from a page and from an API write, and a frame waiting on a held predecessor is busy until the predecessor is sent", async ({
  browser,
}) => {
  const c = await case8();
  // Made before any daemon is named, while creation is allowed.
  const listed = await seededDocument("8b a document that holds a list", LISTED_SEED);
  await nameDaemon(D1);
  await nameDaemon(D2);

  const alice = await c.open(browser, "alice", "a", listed);
  await typeInBlock(alice, "check", "- Checked on the page.");
  await expect.poll(() => storedMarkdown(listed.id)).toContain("- Checked on the page.");
  const written = await editInto(listed.id, "c1", "- Checked through the API.");
  expect(written.status, written.text).toBe(200);
  // The API's list is the check's second, beside the page's, and Markdown keeps two lists apart
  // by their bullets, so it is stored as `* ` items.
  await expect.poll(() => storedMarkdown(listed.id)).toContain("* Checked through the API.");

  const client = await c.client("a", listed);
  const predecessor = client.itemInto("c1", "Held back by the test client.");
  const waiting = client.itemInto("c1", "Waits for the held item.");
  expect((await client.send(waiting)).close, "the frame waiting on its predecessor").toMatchObject(
    BUSY
  );
  expect(await storedMarkdown(listed.id)).not.toContain("Waits for the held item.");
  expect(await guardedParts(listed.id), "no part of the busy frame was kept").toBe("0 0");

  await client.connect();
  expect((await client.send(predecessor)).status, "the predecessor").toBe(1);
  expect((await client.send(waiting)).status, "the frame sent again").toBe(1);
  await expect.poll(() => storedMarkdown(listed.id)).toContain("- Waits for the held item.");
});

// SLOW(>=2s): holds a silence of more than two declaration periods.
test("8c D1 declares below N: the line names D1 with its contract and D2 as not told, and after more than two silent periods the line and the conflict still give its contract", async ({
  browser,
}) => {
  const c = await case8(SILENCE_STEP_MS);
  const document = await seededDocument("8c the first person's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  const d1 = await c.daemon(D1);
  d1.renewing = false;
  await d1.request(N - 1);
  const shown = held([below(D1, N - 1), none(D2)]);

  const alice = await c.open(browser, "alice", "a", document);
  await declinedWith(alice, shown);

  // D1 sends nothing for more than two periods: the step's claim is that span itself, which
  // nothing but the clock tells has passed.
  await sleep(Math.max(0, d1.answeredAt + 2 * PERIOD_MS + 1_000 - Date.now()));
  await afterRecheck("a", "b");
  expect(lastSocket(alice.transport), "the re-check left the page's socket as it was").toBe(
    alice.socket
  );
  await declinedWith(alice, shown);
  const conflict = await editInto(document.id, "r1", "- Written after the silence.");
  expect(heldIn(conflict, "the conflict after D1's silence")).toEqual(shown);
});

// SLOW(>=2s): two processes started again, a page reloaded and read from the Inbox, a test client.
test("8d the second person's line, kept edit, test client and API answers name D2 and a daemon they cannot see, never D1", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8d the second person's document");
  const fresh = await seededDocument("8d the test client's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N - 1);
  const shown = held([none(D2)], true);

  const bob = await c.open(browser, "bob", "a", document);
  expect(admissionWord(bob.transport, bob.socket)).toEqual(shown);
  await declinedWith(bob, shown, D1_BELOW);
  await listPastTheEditor(bob, "r1", "Listed past the editor.");
  await expect(connectionStatus(bob.page)).toContainText(heldEditWords(shown));
  await storedNoList(document.id, "Listed past the editor.");
  await reloaded(bob);
  await declinedWith(bob, shown, D1_BELOW);
  await bob.page.getByTestId("kept-edits-link").click();
  await keptUnder(keptEditsPanel(bob.page), heldEditWords(shown));
  await keptUnder(await openKeptEditsFromInbox(bob.page, document.id), heldEditWords(shown));

  const client = await c.client("a", fresh);
  expect(client.scope(), "the test client is admitted writable").toBe("read-write");
  for (const text of D1_BELOW) expect(client.word()).not.toContain(text);
  expect(JSON.parse(client.word())).toEqual(shown);
  const refused = await client.send(client.listInto("r1", "Listed by the test client."));
  for (const text of D1_BELOW) expect(refused.refusal).not.toContain(text);
  expect(refusalHeld(refused, "the test client's first list")).toEqual(shown);
  await storedNoList(fresh.id, "Listed by the test client.");

  for (const caller of ["bob", "shared"] as const) {
    const conflict = await editInto(fresh.id, "r1", `- Written by ${caller}.`, caller);
    const read = await creationRead(caller);
    for (const said of [conflict.text, read.text]) {
      for (const text of D1_BELOW) expect(said, `${caller}'s answer`).not.toContain(text);
    }
    expect(heldIn(conflict, `${caller}'s write`)).toMatchObject({ hidden: true, state: "held" });
    expect(read.body).toMatchObject({ hidden: true, state: "held" });
    if (caller === "bob") {
      expect(heldIn(conflict, "bob's write")).toEqual(shown);
      expect(read.body).toEqual(shown);
    }
  }
  await storedNoList(fresh.id, "Written by");
});

// SLOW(>=2s): a list made, undone and redone across a re-check, two pages reloaded.
test("8e while held, a shared Redo of a list and a frame sent past the editor are refused and kept with the hold's words, after a reload and from the Inbox, and leave no floor", async ({
  browser,
}) => {
  const c = await case8();
  const redone = await seededDocument("8e the document of the shared Redo");
  const past = await seededDocument("8e the document of the frame past the editor");
  const fresh = await seededDocument("8e the test client's document");

  // No daemon is named yet, so creation is allowed: the list the Redo puts back is made and
  // stored, and the shared Undo takes it out again.
  const alice = await c.open(browser, "alice", "a", redone);
  await madeList(alice, "Redone in the requirement.");
  await undoUntilNoList(alice);
  await expect.poll(() => storedMarkdown(redone.id)).not.toContain("Redone in the requirement.");
  const floor = await floorOf(redone.id);

  await nameDaemon(D1);
  await nameDaemon(D2);
  await afterRecheck("a");
  await readmitted(alice);
  const shown = held([none(D1), none(D2)]);
  expect(admissionWord(alice.transport, alice.socket)).toEqual(shown);
  await redoUntilList(alice);
  await keptWithWords(alice, heldEditWords(shown));
  expect(await storedMarkdown(redone.id)).not.toContain("Redone in the requirement.");
  expect(await floorOf(redone.id), "the refused Redo raised no floor").toBe(floor);

  const other = await c.open(browser, "alice", "a", past);
  await listPastTheEditor(other, "r1", "Listed past the editor.");
  await keptWithWords(other, heldEditWords(shown));
  await storedNoList(past.id, "Listed past the editor.");

  const client = await c.client("a", fresh);
  const refused = await client.send(client.listInto("r1", "Listed by the test client."));
  expect(refusalHeld(refused, "the test client's first list")).toEqual(held([none(D2)], true));
  await storedNoList(fresh.id, "Listed by the test client.");
});

// SLOW(>=2s): two processes started again, a page and a test client.
test("8f while held, a test client's frame whose list waits on a held predecessor gets the busy close, and nothing is stored or relayed", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8f a document that holds no list");
  await nameDaemon(D1);
  await nameDaemon(D2);

  const alice = await c.open(browser, "alice", "a", document);
  const client = await c.client("a", document);
  client.paragraphInto("r1", "Held back by the test client.");
  const waiting = client.listInto("r1", "Waits for the held paragraph.");
  expect((await client.send(waiting)).close, "the frame waiting on its predecessor").toMatchObject(
    BUSY
  );
  await storedNoList(document.id, "Waits for the held paragraph.");
  expect(await guardedParts(document.id), "no part of the busy frame was kept").toBe("0 0");
  await expect(documentEditor(alice.page)).not.toContainText("Waits for the held paragraph.");
  await expect(typedLists(alice.page)).toHaveCount(0);
});

// SLOW(>=2s): two failed reads, each met by a server write and a test client's frame.
test("8g a failed declaration read, then a failed legion_settings read, gives a server write the conflict and a frame with a first list the busy close, and nothing is stored", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8g the first person's document");
  const written = await seededDocument("8g the server write's document");
  const fresh = await seededDocument("8g the test client's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N - 1);
  await (await c.daemon(D2)).request(N);

  const alice = await c.open(browser, "alice", "a", document);
  await declinedWith(alice, held([below(D1, N - 1)]));
  // A's re-check and each socket's admission read the hold too, so A's re-check is held and every
  // socket is admitted before a read is armed to fail: the write or the frame meets the failure.
  await holdRecheck("a");
  for (const read of ["declarations", "legion_settings"] as const) {
    const client = await c.client("a", fresh);
    await failHoldRead("a", read);
    const conflict = await editInto(
      written.id,
      "r1",
      `- Written while ${read} fails.`,
      "alice",
      "a"
    );
    expect(heldIn(conflict, `the write while ${read} fails`)).toEqual({ state: "unread" });
    await failHoldRead("a", read);
    const sent = await client.send(client.listInto("r1", `Sent while ${read} fails.`));
    expect(sent.close, `the frame while ${read} fails`).toMatchObject(BUSY);
  }
  await releaseRecheck("a");
  await storedNoList(written.id, "fails.");
  await storedNoList(fresh.id, "fails.");
  await expect(typedLists(alice.page)).toHaveCount(0);
});

// SLOW(>=2s): two pages and a test client across a re-check of both processes.
test("8h D2 declares N: the first person's line names D1 alone, the second's only a hidden daemon, and the test client's word and refusal and the API answers withhold D1", async ({
  browser,
}) => {
  const c = await case8();
  const first = await seededDocument("8h the first person's document");
  const second = await seededDocument("8h the second person's document");
  const fresh = await seededDocument("8h the test client's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N - 1);
  const d2 = await c.daemon(D2);

  const alice = await c.open(browser, "alice", "a", first);
  const bob = await c.open(browser, "bob", "b", second);
  const client = await c.client("a", fresh);
  await declinedWith(alice, held([below(D1, N - 1), none(D2)]));
  await declinedWith(bob, held([none(D2)], true), D1_BELOW);

  await d2.request(N);
  await afterRecheck("a", "b");
  const aliceShown = held([below(D1, N - 1)]);
  const bobShown = held([], true);
  await readmitted(alice);
  expect(admissionWord(alice.transport, alice.socket)).toEqual(aliceShown);
  await declinedWith(alice, aliceShown);
  const conflict = await editInto(first.id, "r1", "- A first list once D2 declared N.");
  expect(heldIn(conflict, "alice's write once D2 declared N")).toEqual(aliceShown);
  await readmitted(bob);
  expect(admissionWord(bob.transport, bob.socket)).toEqual(bobShown);
  await declinedWith(bob, bobShown, D1_BELOW);

  await client.revoked();
  await client.connect();
  for (const text of D1_BELOW) expect(client.word()).not.toContain(text);
  expect(JSON.parse(client.word())).toEqual(bobShown);
  const refused = await client.send(client.listInto("r1", "Listed once D2 declared N."));
  for (const text of D1_BELOW) expect(refused.refusal).not.toContain(text);
  expect(refusalHeld(refused, "the test client's first list")).toEqual(bobShown);

  for (const caller of ["bob", "shared"] as const) {
    const write = await editInto(fresh.id, "r1", `- Written by ${caller}.`, caller);
    const read = await creationRead(caller);
    for (const said of [write.text, read.text]) {
      for (const text of D1_BELOW) expect(said, `${caller}'s answer`).not.toContain(text);
    }
    expect(heldIn(write, `${caller}'s write`)).toEqual(bobShown);
    expect(read.body).toEqual(bobShown);
  }
  await storedNoList(fresh.id, "Listed once D2 declared N.");
  await storedNoList(first.id, "A first list once D2 declared N.");
});

// SLOW(>=2s): two processes started again, a page across a re-check.
test("8i the shared token's request naming D1's session and declaring N declares nothing: a first list is still declined and the line names D1", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8i the first person's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N - 1);
  await (await c.daemon(D2)).request(N);
  const shown = held([below(D1, N - 1)]);

  const alice = await c.open(browser, "alice", "a", document);
  await declinedWith(alice, shown);
  const named = await answer("POST", `/api/v1/issues/${document.key}/comments`, {
    body: { actor: { id: `legion-daemon:${D1}`, kind: "session" }, body: "Named as D1's daemon." },
    caller: "shared",
    headers: { "Legion-Daemon-Contract": String(N) },
  });
  expect(named.status, named.text).toBe(201);
  await afterRecheck("a");
  expect(lastSocket(alice.transport), "the re-check left the page's socket as it was").toBe(
    alice.socket
  );
  await declinedWith(alice, shown);
  expect(await storedDeclaration(D1), "D1's stored declaration").toBe(String(N - 1));
});

// SLOW(>=2s): a page and every server writer of case 2.
test("8j case 2's writers again: each conflict names D1 alone, and no floor is left", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8j the first person's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N - 1);
  await (await c.daemon(D2)).request(N);
  const shown = held([below(D1, N - 1)]);

  const alice = await c.open(browser, "alice", "a", document);
  await declinedWith(alice, shown);
  for (const writer of serverWriters) {
    const run = await writer.run("alice", "a");
    expect(heldIn(run.answer, writer.name), writer.name).toEqual(shown);
    await run.storedNothing();
  }
});

// SLOW(>=2s): B's re-check held, released, and a page on B across it.
test("8k D1 declares N+1 by one whoami to A: a write to B, whose re-check is held, lands naming D1 at N+1, and once B's re-check runs the page's list lands the same", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8k the first person's document");
  const fresh = await seededDocument("8k the API write's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  const d1 = await c.daemon(D1);
  await d1.request(N - 1);
  await (await c.daemon(D2)).request(N);

  const alice = await c.open(browser, "alice", "b", document);
  await declinedWith(alice, held([below(D1, N - 1)]));
  // Each step starts B again, so B may have run no pass yet. One reads D1 below N first: a write
  // judged by B's last re-check would be refused.
  await afterRecheck("b");
  await holdRecheck("b");
  d1.renewing = false;
  await d1.request(N + 1, "a");
  const mark = landingLines("b").length;
  const written = await editInto(fresh.id, "r1", "- Listed through B.", "alice", "b");
  expect(written.status, written.text).toBe(200);
  await expect
    .poll(() => landingLines("b").slice(mark), { timeout: 30_000 })
    .toEqual([
      expect.objectContaining({ rows: AT_N_AND_ABOVE, writer: "/api/v1/artifacts/{id}/edits" }),
    ]);
  d1.renewing = true;

  await releaseRecheck("b");
  await afterRecheck("b");
  await readmitted(alice);
  expect(admissionWord(alice.transport, alice.socket)).toEqual({ state: "allowed" });
  await expect(holdLine(alice.page)).toHaveText("");
  const pageMark = landingLines("b").length;
  await madeList(alice, "Made once B's re-check ran.");
  await expect
    .poll(() => landingLines("b").slice(pageMark), { timeout: 30_000 })
    .toEqual([expect.objectContaining({ rows: AT_N_AND_ABOVE, writer: "document socket" })]);
});

// SLOW(>=2s): two processes started again, a page across a re-check.
test("8l the shared token's request naming D1's session with no header stores nothing, and creation stays allowed", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8l the first person's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N + 1);
  await (await c.daemon(D2)).request(N);

  const alice = await c.open(browser, "alice", "a", document);
  expect(admissionWord(alice.transport, alice.socket)).toEqual({ state: "allowed" });
  const named = await answer("POST", `/api/v1/issues/${document.key}/comments`, {
    body: { actor: { id: `legion-daemon:${D1}`, kind: "session" }, body: "Named as D1's daemon." },
    caller: "shared",
  });
  expect(named.status, named.text).toBe(201);
  await afterRecheck("a");
  expect(lastSocket(alice.transport), "the re-check left the page's socket as it was").toBe(
    alice.socket
  );
  await madeList(alice, "Made after the shared token's request.");
  expect(await storedDeclaration(D1), "D1's stored declaration").toBe(String(N + 1));
});

// SLOW(>=2s): a test client's guarded part stored, then landed after a declaration change.
test("8m a guarded part stored while D1 is at N+1 lands after D1 declares below N, its landing line giving its arrival time and D1 at N+1", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8m the test client's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  const d1 = await c.daemon(D1);
  await d1.request(N + 1);
  await (await c.daemon(D2)).request(N);

  const alice = await c.open(browser, "alice", "a", document);
  const client = await c.client("a", document);
  const predecessor = client.paragraphInto("r1", "Held back by the test client.");
  const part = client.listInto("r1", "Stored as a guarded part.");
  const sentAt = Date.now();
  client.sendOnly(part);
  await expect
    .poll(() => guardedRead(document.id), {
      message: "the part is stored guarded, with the read that judged it",
      timeout: 30_000,
    })
    .toEqual(AT_N_AND_ABOVE);

  const mark = landingLines("a").length;
  const beforeBelow = Date.now();
  await d1.request(N - 1);
  // D1's change makes the client's word held, so a re-check closes its socket; the predecessor
  // goes on the socket admitted after it, and the part stored before lands while held.
  await client.revoked();
  await client.connect();
  expect((await client.send(predecessor)).status, "the predecessor").toBe(1);
  await expect
    .poll(() => landingLines("a").slice(mark), { timeout: 30_000 })
    .toEqual([expect.objectContaining({ rows: AT_N_AND_ABOVE, writer: "guarded part" })]);
  const [landing] = landingLines("a").slice(mark);
  const at = Date.parse(landing?.at ?? "");
  expect(at, "the landing line's time is the part's arrival").toBeGreaterThanOrEqual(sentAt);
  expect(at, "the landing line's time is the part's arrival").toBeLessThan(beforeBelow);
  await expect.poll(() => storedMarkdown(document.id)).toContain("- Stored as a guarded part.");
  await expect(documentEditor(alice.page)).toContainText("Stored as a guarded part.");
});

// SLOW(>=2s): every server writer of case 2 and a page, each with a later list.
test("8n with D1 at N+1, each writer's and a page's first list writes one landing line with its judging read's rows, and a later list writes none", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8n the page's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N + 1);
  await (await c.daemon(D2)).request(N);

  const start = landingLines("a").length;
  const startOnB = landingLines("b").length;
  const expected: unknown[] = [];
  for (const writer of serverWriters) {
    const run = await writer.run("alice", "a");
    expect(run.answer.status, `${writer.name}: ${run.answer.text}`).toBeLessThan(300);
    expected.push(expect.objectContaining({ rows: AT_N_AND_ABOVE, writer: writer.landing }));
    await expect
      .poll(() => landingLines("a").slice(start), { message: writer.name, timeout: 30_000 })
      .toEqual(expected);
    const later = await run.later();
    expect(later.status, `${writer.name}'s later list: ${later.text}`).toBe(200);
  }

  const alice = await c.open(browser, "alice", "a", document);
  await madeList(alice, "The page's first list.");
  expected.push(expect.objectContaining({ rows: AT_N_AND_ABOVE, writer: "document socket" }));
  await expect.poll(() => landingLines("a").slice(start), { timeout: 30_000 }).toEqual(expected);
  await madeList(alice, "The page's later list.");
  expect(landingLines("a").slice(start), "no later list wrote a landing line").toEqual(expected);
  expect(landingLines("b").slice(startOnB), "no write of the step reached B").toEqual([]);
});

// SLOW(>=2s): B's re-check held while two test clients and an API write meet D1's change.
test("8o with B's re-check held, D1 declaring below N through A refuses the first list and the parking frame of clients admitted on B while allowed, and B's API write; after B's re-check a list added back is refused", async ({
  browser,
}) => {
  const c = await case8();
  const emptied = await seededDocument("8o the document whose list is removed");
  const first = await seededDocument("8o the first test client's document");
  const second = await seededDocument("8o the second test client's document");
  const written = await seededDocument("8o the API write's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  const d1 = await c.daemon(D1);
  await d1.request(N + 1);
  await (await c.daemon(D2)).request(N);

  const alice = await c.open(browser, "alice", "b", emptied);
  await madeList(alice, "Removed again.");
  await undoUntilNoList(alice);
  await expect.poll(() => storedMarkdown(emptied.id)).not.toContain("Removed again.");

  // Each step starts B again, so B may have run no pass yet. One reads D1 at N+1 first: a frame or
  // a write judged by B's last re-check would be allowed.
  await afterRecheck("b");
  await holdRecheck("b");
  const one = await c.client("b", first);
  const two = await c.client("b", second);
  expect(JSON.parse(one.word())).toEqual({ state: "allowed" });
  expect(JSON.parse(two.word())).toEqual({ state: "allowed" });
  await d1.request(N - 1, "a");
  const aliceShown = held([below(D1, N - 1)]);

  const refused = await one.send(one.listInto("r1", "The first client's first list."));
  expect(refusalHeld(refused, "the first client's first list")).toEqual(held([], true));
  two.paragraphInto("r1", "Held back by the second client.");
  const parked = await two.send(two.listInto("r1", "Waits for the second client's paragraph."));
  expect(parked.close, "the second client's parking frame").toMatchObject(BUSY);
  const conflict = await editInto(written.id, "r1", "- Written to the held process.", "alice", "b");
  expect(heldIn(conflict, "the write to the held process")).toEqual(aliceShown);
  await storedNoList(first.id, "The first client's first list.");
  await storedNoList(second.id, "Waits for the second client's paragraph.");
  await storedNoList(written.id, "Written to the held process.");

  await releaseRecheck("b");
  await afterRecheck("b");
  await readmitted(alice);
  expect(admissionWord(alice.transport, alice.socket)).toEqual(aliceShown);
  await declinedWith(alice, aliceShown);
  await listPastTheEditor(alice, "r1", "Added back past the editor.");
  await expect(connectionStatus(alice.page)).toContainText(heldEditWords(aliceShown));
  const back = await editInto(emptied.id, "r1", "- Added back through the API.", "alice", "b");
  expect(heldIn(back, "the list added back through the API")).toEqual(aliceShown);
  expect(await storedMarkdown(emptied.id)).not.toContain("Added back");
});

// SLOW(>=2s): two processes started again, a page across a re-check.
test("8p D1 declares N, then makes a request with no header: creation is held again and the line names D1", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8p the first person's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  const d1 = await c.daemon(D1);
  await d1.request(N);
  await (await c.daemon(D2)).request(N);

  const alice = await c.open(browser, "alice", "a", document);
  expect(admissionWord(alice.transport, alice.socket)).toEqual({ state: "allowed" });
  await d1.request(null);
  await afterRecheck("a");
  await readmitted(alice);
  const shown = held([none(D1)]);
  expect(admissionWord(alice.transport, alice.socket)).toEqual(shown);
  await declinedWith(alice, shown);
});

// SLOW(>=2s): holds a silence of more than two declaration periods.
test("8q D1 silent past two periods while D2 renews once: the line and the conflict name D1 as making no request, the second person's answers only a hidden daemon, and one renewal by D1 releases it", async ({
  browser,
}) => {
  const c = await case8(SILENCE_STEP_MS);
  const first = await seededDocument("8q the first person's document");
  const second = await seededDocument("8q the second person's document");
  const fresh = await seededDocument("8q the test client's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  const d1 = await c.daemon(D1);
  const d2 = await c.daemon(D2);
  d1.renewing = false;
  d2.renewing = false;
  await d2.request(N);
  await d1.request(N);

  const alice = await c.open(browser, "alice", "a", first);
  const bob = await c.open(browser, "bob", "b", second);
  const client = await c.client("a", fresh);
  expect(admissionWord(alice.transport, alice.socket)).toEqual({ state: "allowed" });
  await d1.request(N);
  const lastFromD1 = d1.answeredAt;
  // D2 renews once, half a period after D1's last request: the step names that moment, which
  // only the clock reaches.
  await sleep(Math.max(0, lastFromD1 + PERIOD_MS / 2 - Date.now()));
  await d2.request(N);
  // D1 sends nothing for more than two periods: the step's claim is that span itself, which
  // nothing but the clock tells has passed.
  await sleep(Math.max(0, lastFromD1 + 2 * PERIOD_MS + 1_000 - Date.now()));

  await afterRecheck("a", "b");
  const aliceShown = held([lapsed(D1)]);
  const bobShown = held([], true);
  await readmitted(alice);
  expect(admissionWord(alice.transport, alice.socket)).toEqual(aliceShown);
  await declinedWith(alice, aliceShown, [`"${D2}"`, String(N)]);
  const conflict = await editInto(first.id, "r1", "- Written while D1 is silent.");
  expect(heldIn(conflict, "alice's write while D1 is silent")).toEqual(aliceShown);
  await readmitted(bob);
  expect(admissionWord(bob.transport, bob.socket)).toEqual(bobShown);
  await declinedWith(bob, bobShown, [`"${D1}"`]);
  await client.revoked();
  await client.connect();
  expect(JSON.parse(client.word())).toEqual(bobShown);
  const bobsWrite = await editInto(fresh.id, "r1", "- Written by bob while D1 is silent.", "bob");
  expect(heldIn(bobsWrite, "bob's write while D1 is silent")).toEqual(bobShown);
  expect(Date.now(), "every reading came before D2's own record lapsed").toBeLessThan(
    d2.answeredAt + 2 * PERIOD_MS
  );

  d2.renewing = true;
  await d2.request(N);
  await d1.request(N);
  d1.renewing = true;
  await afterRecheck("a");
  await readmitted(alice);
  expect(admissionWord(alice.transport, alice.socket)).toEqual({ state: "allowed" });
  await expect(holdLine(alice.page)).toHaveText("");
});

// SLOW(>=2s): a page across three re-checks.
test("8r D3 named holds creation and its line names it; its row removed, creation is allowed again and its requests below N hold nothing", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8r the first person's document");
  const fresh = await seededDocument("8r the API write's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N);
  await (await c.daemon(D2)).request(N);

  const alice = await c.open(browser, "alice", "a", document);
  await nameDaemon(D3);
  await afterRecheck("a");
  await readmitted(alice);
  const shown = held([none(D3)]);
  expect(admissionWord(alice.transport, alice.socket)).toEqual(shown);
  await declinedWith(alice, shown);

  await unnameDaemon(D3);
  await afterRecheck("a");
  await readmitted(alice);
  expect(admissionWord(alice.transport, alice.socket)).toEqual({ state: "allowed" });
  await expect(holdLine(alice.page)).toHaveText("");
  await (await c.daemon(D3)).request(N - 1);
  await afterRecheck("a");
  expect(lastSocket(alice.transport), "D3's request left the page's socket as it was").toBe(
    alice.socket
  );
  await madeList(alice, "Made once D3 was no longer named.");
  const written = await editInto(fresh.id, "r1", "- Written once D3 declared below N.");
  expect(written.status, written.text).toBe(200);
  expect((await creationRead("alice")).body).toEqual({ state: "allowed" });
});

// SLOW(>=2s): a list made, undone and made again on a page.
test("8s the document whose list was removed gets its list back: a second landing line", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8s the first person's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  await (await c.daemon(D1)).request(N + 1);
  await (await c.daemon(D2)).request(N);

  const alice = await c.open(browser, "alice", "a", document);
  const mark = landingLines("a").length;
  const line = expect.objectContaining({ rows: AT_N_AND_ABOVE, writer: "document socket" });
  await madeList(alice, "The document's first list.");
  await expect.poll(() => landingLines("a").slice(mark), { timeout: 30_000 }).toEqual([line]);
  await undoUntilNoList(alice);
  await expect.poll(() => storedMarkdown(document.id)).not.toContain("first list.");
  await madeList(alice, "The list back.");
  await expect.poll(() => landingLines("a").slice(mark), { timeout: 30_000 }).toEqual([line, line]);
});

// SLOW(>=2s): seven requests to two processes, a page and both processes' logs.
test("8t one declaration line per change and none for the shared token's requests, and a daemon note on each accepted daemon request's access line alone", async ({
  browser,
}) => {
  const c = await case8();
  const document = await seededDocument("8t the first person's document");
  await nameDaemon(D1);
  await nameDaemon(D2);
  const d1 = await c.daemon(D1);
  const d2 = await c.daemon(D2);
  d1.renewing = false;
  d2.renewing = false;
  const marks = { a: declarationLines("a").length, b: declarationLines("b").length };
  const startedAt = Date.now();

  const requests = [
    { contract: N - 1, daemon: d1, target: "a", userAgent: "case8t-d1-below" },
    { contract: N - 1, daemon: d1, target: "b", userAgent: "case8t-d1-unchanged" },
    { contract: N, daemon: d2, target: "b", userAgent: "case8t-d2-at-n" },
    { contract: N, daemon: d1, target: "b", userAgent: "case8t-d1-at-n" },
    { contract: null, daemon: d1, target: "a", userAgent: "case8t-d1-no-header" },
  ] as const;
  for (const [index, { contract, daemon, target, userAgent }] of requests.entries()) {
    await daemon.request(contract, target, userAgent);
    if (index === 2) {
      const named = await answer("POST", `/api/v1/issues/${document.key}/comments`, {
        body: { actor: { id: `legion-daemon:${D1}`, kind: "session" }, body: "Named as D1." },
        caller: "shared",
        headers: { "Legion-Daemon-Contract": String(N), "User-Agent": "case8t-shared" },
        process: "a",
      });
      expect(named.status, named.text).toBe(201);
    }
  }
  const endedAt = Date.now();

  const changes = (target: "a" | "b") =>
    declarationLines(target)
      .slice(marks[target])
      .map(({ new: declared, old, project }) => ({ new: declared, old, project }));
  await expect
    .poll(() => ({ a: changes("a"), b: changes("b") }), { timeout: 30_000 })
    .toEqual({
      a: [
        { new: N - 1, old: "none", project: D1 },
        { new: "none", old: N, project: D1 },
      ],
      b: [
        { new: N, old: "none", project: D2 },
        { new: N, old: N - 1, project: D1 },
      ],
    });
  for (const target of ["a", "b"] as const) {
    for (const line of declarationLines(target).slice(marks[target])) {
      const at = Date.parse(line.at);
      expect(at, `the time of ${JSON.stringify(line)}`).toBeGreaterThanOrEqual(startedAt);
      expect(at, `the time of ${JSON.stringify(line)}`).toBeLessThanOrEqual(endedAt);
    }
  }

  for (const { contract, daemon, target, userAgent } of requests) {
    await expect
      .poll(() => accessLines(target, userAgent), { message: userAgent, timeout: 30_000 })
      .toEqual([
        expect.stringContaining(
          ` daemon_session=legion-daemon:${daemon.project} daemon_contract=${contract ?? "none"}`
        ),
      ]);
  }
  await expect.poll(() => accessLines("a", "case8t-shared"), { timeout: 30_000 }).toHaveLength(1);
  const [shared] = accessLines("a", "case8t-shared");
  expect(shared, "the shared token's access line").toContain(` caller=legion-daemon:${D1} `);
  expect(shared, "the shared token's access line").not.toContain("daemon_session=");

  const alice = await c.open(browser, "alice", "a", document);
  const shown = held([none(D1)]);
  expect(admissionWord(alice.transport, alice.socket)).toEqual(shown);
  await declinedWith(alice, shown);
});
