/** @stack real with the page-update check on, what pages ordinarily send is applied and stored
 *  with no refusal: edits of every typed kind from pages on two processes, concurrent body-row
 *  deletions whose merge breaks a count rule, the retype of a paragraph inside an ask, a stored
 *  document already outside the schema, three reconnects with an edit still pending, and a
 *  page's setMarkdown of proof metadata holding a mark nested past the reader's bound, over one
 *  Postgres */
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import { DOCUMENT_TOO_LARGE_CLOSE_CODE } from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { baseUrl, createIssue, createProject } from "./api";
import { servedStagedCreatableSince } from "./block-schema";
import {
  admittedSocket,
  answerStatus,
  attachFrames,
  contextOn,
  lastSocket,
  pinContext,
  type RoomAnswer,
  refusalCloses,
  roomOverSocket,
  routedPage,
  servingCommits,
  socketAnswers,
  storedMarkdown,
} from "./document-checks";
import { type ClientClockRange, carriesClocks, type DocumentFrame } from "./document-frames";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  editorMemory,
  lastFrameIndex,
  mountedEditorHandle,
  paste,
  placeCaret,
  selectTextIn,
  updateHolds,
} from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { pendingEditRows } from "./kept-edits";
import {
  deregisterKilledProcess,
  killProcess,
  restoreProcesses,
  startProcess,
  stopProcess,
} from "./process-control";
import {
  holdPersistenceOn,
  injectOutsideSchemaOn,
  processRequest,
  readTree,
  type TreeNode,
  treeText,
  yjsStateOn,
} from "./process-hooks";
import type { ProxiedSocket } from "./round-robin-proxy";
import { type Browser, type BrowserContext, expect, type Page, type TestInfo, test } from "./test";
import { editorCreates, kindIssue, kinds, manifest, PASTED } from "./typed-kinds";

/**
 * The browser rows of ordinary page edits under the page-update check. Every page is alice's, in
 * a context pinned to one Dispatch process (`contextOn`), with its document sockets routed
 * (`documentTransport`) and its mounted editor exposed. A process's room and a fresh load of the
 * stored history are read through `GET .../_test/yjs-state` at that process's own port
 * (`yjsStateOn`), and the API read through `GET /api/v1/artifacts/{id}/text` at each process's
 * port (`processRequest`). Runs in two-process mode alone (`bun run e2e:multiprocess`).
 */

/** An envoy-dispatch built from `main`, which the differential row runs both processes on before
 *  it runs them on this tree's build: a path, absolute or from packages/envoy. */
const mainBinary = process.env.DISPATCH_E2E_MAIN_BINARY;

/** One page of a context pinned to one process, on one document. */
interface OnePage {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly transport: DocumentTransport;
  readonly process: DispatchProcess;
}

/** Opens issue `issueKey`'s spec as alice on Dispatch `target`, routed and exposed, and waits until
 *  its editor shows `text`, it is connected and its editor is mounted. With `clock`, the page's
 *  clock is installed first, so a row moves the editor's undo grouping on. */
async function openOn(
  browser: Browser,
  target: DispatchProcess,
  issueKey: string,
  text: string,
  { clock = false }: { clock?: boolean } = {}
): Promise<OnePage> {
  const context = await contextOn(browser, target);
  const { page, transport } = await routedPage(context);
  if (clock) await page.clock.install();
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(documentEditor(page)).toContainText(text);
  await expect(connectedDot(page)).toHaveText("connected");
  await mountedEditorHandle(page);
  return { context, page, process: target, transport };
}

/** What every update `transport` carried after the frame numbered `after` was answered: "applied"
 *  once each was answered 1, and otherwise what is still out or what was answered 0. */
function answeredSince(transport: DocumentTransport, after: number): string {
  const sent = transport
    .clientFrames()
    .filter((frame) => frame.index > after && frame.sync === "update");
  if (sent.length === 0) return "nothing sent";
  const statuses = statusesOf(transport, sent);
  if (statuses.every((status) => status === 1)) return "applied";
  return `answered ${JSON.stringify(statuses)}`;
}

/** The status the server answered each of `frames` with, or undefined for one it has not
 *  answered yet: each socket's pairing (`socketAnswers`) read once. */
function statusesOf(
  transport: DocumentTransport,
  frames: readonly DocumentFrame[]
): (number | undefined)[] {
  const answers = new Map<number, number | undefined>();
  for (const socket of new Set(frames.map((frame) => frame.socket))) {
    for (const { frame, status } of socketAnswers(transport, socket)) {
      answers.set(frame.index, status);
    }
  }
  return frames.map((frame) => answers.get(frame.index));
}

/** Asserts the server sent `page` no Stateless message on any socket: its refusal message is
 *  one. */
function expectNoStateless(page: OnePage, what: string): void {
  expect(
    page.transport.serverFrames().flatMap((frame) => frame.stateless ?? []),
    `${what}: no refusal message`
  ).toEqual([]);
}

/** Asserts no socket of `page` was closed by the server or met a refusal message. */
function expectNoServerClose(page: OnePage, what: string): void {
  expect(
    page.transport.closes().filter((close) => close.by === "server"),
    `${what}: the server closed no socket of the page on ${page.process}`
  ).toEqual([]);
  expectNoStateless(page, what);
}

/** The type of the block whose id is `blockId` in `page`'s mounted editor, if it holds one, and
 *  the type of its parent. */
function blockIn(page: Page, blockId: string | null) {
  return documentEditor(page).evaluate((dom, blockId) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) return undefined;
    const { doc } = handle.view.state;
    let found: { type: string; parent: string } | undefined;
    doc.descendants((node, position) => {
      if (node.attrs.blockId !== blockId) return;
      found = { parent: doc.resolve(position).parent.type.name, type: node.type.name };
    });
    return found;
  }, blockId);
}

/** The element of `tree` whose `blockId` is `blockId`, with the name of its parent. */
function findBlock(
  tree: readonly TreeNode[],
  blockId: string,
  parent = "doc"
): { name: string; parent: string } | undefined {
  for (const node of tree) {
    if (!("name" in node)) continue;
    if (node.attrs.blockId === blockId) return { name: node.name, parent };
    const inside = findBlock(node.children, blockId, node.name);
    if (inside !== undefined) return inside;
  }
  return undefined;
}

/** The type and parent of block `blockId` in a fresh load of `artifactId`'s stored history on
 *  Dispatch A. */
async function storedBlock(artifactId: string, blockId: string) {
  const { stored } = await yjsStateOn("a", artifactId);
  return stored === null ? undefined : findBlock(readTree(stored).tree, blockId);
}

/** The staged type's creatable_since as both processes serve it. */
async function servedStagedOnBoth(): Promise<(number | undefined)[]> {
  return Promise.all([servedStagedCreatableSince("a"), servedStagedCreatableSince("b")]);
}

/** The ordinary edits of one kind's document, made alternately by a page on A and a page on B:
 *  each is applied by the server it went to, stored, and shown by the other page. Answers the
 *  names of the sequences it ran. */
async function editKind(browser: Browser, kind: string): Promise<string[]> {
  // For a kind this build does not create, both processes serve the staged creatable_since
  // before the seed's write, and the shipped one again before any page opens.
  const issue = await kindIssue(
    kind,
    { project: "ORDINARY", title: `Ordinary edits of ${kind}` },
    (since) => expect.poll(servedStagedOnBoth).toEqual([since, since])
  );
  const id = issue.primary_artifact_id;
  const body = `Edit the ${kind} body.`;
  const a = await openOn(browser, "a", issue.key, body, { clock: true });
  const b = await openOn(browser, "b", issue.key, body, { clock: true });
  const ran: string[] = [];
  try {
    const edit = async (
      name: string,
      actor: OnePage,
      other: OnePage,
      act: () => Promise<void>,
      reached: () => Promise<void>,
      stored: () => Promise<void>
    ) => {
      // The editor's undo history groups steps by the page's clock: each sequence moves it a
      // second on, so an undo takes back that sequence's edit alone.
      await actor.page.clock.fastForward(1_000);
      const after = lastFrameIndex(actor.transport);
      await act();
      await expect
        .poll(() => answeredSince(actor.transport, after), {
          message: `${kind} ${name} on ${actor.process}: the server applied every update`,
          timeout: 30_000,
        })
        .toBe("applied");
      await reached();
      await stored();
      expectNoServerClose(other, `${kind} ${name}`);
      ran.push(name);
    };
    const markdown =
      (text: string, present = true) =>
      async () => {
        const poll = expect.poll(() => storedMarkdown(id), {
          message: `${kind}: the stored text ${present ? "holds" : "lacks"} ${text}`,
          timeout: 30_000,
        });
        await (present ? poll.toContain(text) : poll.not.toContain(text));
      };

    await edit(
      "type",
      a,
      b,
      async () => {
        await placeCaret(a.page, "after", body);
        await a.page.keyboard.type(" Typed words.");
      },
      () => expect(documentEditor(b.page)).toContainText(`${body} Typed words.`),
      markdown("Typed words.")
    );
    await edit(
      "paste",
      b,
      a,
      async () => {
        await placeCaret(b.page, "after", "Typed words.");
        await paste(b.page, PASTED);
      },
      async () => {
        await expect(documentEditor(a.page)).toContainText("A second pasted paragraph.");
        await expect(documentEditor(a.page).locator("strong", { hasText: "bold" })).toHaveCount(1);
      },
      markdown("A second pasted paragraph.")
    );
    await edit(
      "insert-paragraph",
      a,
      b,
      async () => {
        await placeCaret(a.page, "after", "A second pasted paragraph.");
        await a.page.keyboard.press("Enter");
        await a.page.keyboard.type("Inserted paragraph.");
      },
      () => expect(documentEditor(b.page)).toContainText("Inserted paragraph."),
      markdown("Inserted paragraph.")
    );
    await edit(
      "delete-paragraph",
      b,
      a,
      async () => {
        await selectTextIn(b.page, documentEditor(b.page), "Inserted paragraph.");
        await b.page.keyboard.press("Backspace");
        await b.page.keyboard.press("Backspace");
      },
      () => expect(documentEditor(a.page)).not.toContainText("Inserted paragraph."),
      markdown("Inserted paragraph.", false)
    );
    await edit(
      "undo-paragraph",
      b,
      a,
      () => b.page.keyboard.press("ControlOrMeta+z"),
      () => expect(documentEditor(a.page)).toContainText("Inserted paragraph."),
      markdown("Inserted paragraph.")
    );

    // No menu offers a typed block, so the block is inserted by the mounted editor's own retype
    // command, which keeps the paragraph's id on the block it becomes.
    if (kind !== "plain" && editorCreates(kind)) {
      const handle = await mountedEditorHandle(a.page);
      let blockId: string | null = null;
      await edit(
        "insert-block",
        a,
        b,
        async () => {
          await placeCaret(a.page, "after", "Insertion slot.");
          // placeCaret waited for the selection to land, so one read of its block id is final.
          blockId = await handle.evaluate((mounted) => mounted.blockIdAtSelection());
          const retyped = await handle.evaluate(
            (mounted, { blockId, kind }) => blockId !== null && mounted.retypeBlock(blockId, kind),
            { blockId, kind }
          );
          expect(retyped, `retypeBlock(${kind}) ran`).toBe(true);
        },
        () => expect.poll(async () => (await blockIn(b.page, blockId))?.type).toBe(kind),
        () =>
          expect
            .poll(
              async () => (blockId === null ? undefined : (await storedBlock(id, blockId))?.name),
              {
                timeout: 30_000,
              }
            )
            .toBe(kind)
      );
      await edit(
        "delete-block",
        b,
        a,
        async () => {
          await selectTextIn(
            b.page,
            documentEditor(b.page),
            "Before insertion.Insertion slot.After insertion."
          );
          await b.page.keyboard.press("Backspace");
        },
        () => expect.poll(async () => blockIn(a.page, blockId)).toBeUndefined(),
        () =>
          expect
            .poll(async () => (blockId === null ? "none" : await storedBlock(id, blockId)), {
              timeout: 30_000,
            })
            .toBeUndefined()
      );
      await edit(
        "undo-block",
        b,
        a,
        () => b.page.keyboard.press("ControlOrMeta+z"),
        () => expect.poll(async () => (await blockIn(a.page, blockId))?.type).toBe(kind),
        () =>
          expect
            .poll(
              async () => (blockId === null ? undefined : (await storedBlock(id, blockId))?.name),
              {
                timeout: 30_000,
              }
            )
            .toBe(kind)
      );
      await handle.dispose();
    }
    for (const page of [a, b]) {
      expectNoServerClose(page, kind);
      expect(
        new Set(page.transport.clientFrames().map((frame) => frame.socket)).size,
        `${kind}: the page on ${page.process} kept its one socket`
      ).toBe(1);
      expect(refusalCloses(page.transport)).toEqual([]);
    }
    return ran;
  } finally {
    await a.context.close();
    await b.context.close();
  }
}

test.beforeEach(async () => {
  await createProject({ key: "ORDINARY", name: "Ordinary edits" });
  const reset = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(reset.status, "POST /_proxy/reset").toBe(204);
});

// SLOW(>=2s): nine documents, each edited by two pages on two processes through up to eight
// sequences, each waiting for the server's answer, the other page and the stored text.
test("each kind the manifest reads takes typing, a paste, inserted and deleted blocks and undo from a page on each process: each edit is stored and reaches the other page, and no page closes", async ({
  browser,
}, testInfo) => {
  test.setTimeout(480_000);
  testInfo.annotations.push({
    description: JSON.stringify(await servingCommits()),
    type: "serving commits",
  });
  const paragraphs = ["type", "paste", "insert-paragraph", "delete-paragraph", "undo-paragraph"];
  const blocks = ["insert-block", "delete-block", "undo-block"];
  const covered: Record<string, string[]> = {};
  for (const kind of kinds) covered[kind] = await editKind(browser, kind);
  expect(covered).toEqual(
    Object.fromEntries(
      kinds.map((kind) => [
        kind,
        kind !== "plain" && editorCreates(kind) ? [...paragraphs, ...blocks] : paragraphs,
      ])
    )
  );
});

/** The first table of the tree `state` holds: its rows' types and each row's cells' text. */
function tableOf(state: Uint8Array): { rows: string[]; cells: string[][] } | undefined {
  const table = readTree(state).tree.find(
    (node): node is Extract<TreeNode, { name: string }> => "name" in node && node.name === "table"
  );
  if (table === undefined) return undefined;
  const text = (node: TreeNode): string =>
    "text" in node
      ? node.text.map(({ insert }) => (typeof insert === "string" ? insert : "")).join("")
      : node.children.map(text).join("");
  const rows = table.children.filter(
    (row): row is Extract<TreeNode, { name: string }> => "name" in row
  );
  return { cells: rows.map((row) => row.children.map(text)), rows: rows.map((row) => row.name) };
}

/** What a row reads of the document on one build, to compare with what the other build gives for
 *  the same steps: each process's room, each process's room after both processes started again
 *  (a fresh load from the store), and each process's API read. */
interface DeletionsOutcome {
  readonly rooms: Record<DispatchProcess, unknown>;
  readonly loads: Record<DispatchProcess, unknown>;
  readonly reads: Record<DispatchProcess, { status: number; body: unknown }>;
}

/** A read's answer with what differs between two documents of the same steps taken out: the
 *  stored text of an answer 200, the code of a refusal. */
function comparableRead(status: number, body: string): { status: number; body: unknown } {
  if (status !== 200) return { body: { code: /"code":"([^"]+)"/u.exec(body)?.[1] }, status };
  const parsed: unknown = JSON.parse(body);
  const markdown =
    typeof parsed === "object" && parsed !== null && "markdown" in parsed
      ? parsed.markdown
      : undefined;
  return { body: { markdown }, status };
}

/** A room's answer over a socket, with block ids taken out: its tree, or the close it gave. */
type ComparableRoom = { readonly tree: TreeNode[] } | { readonly close: RoomAnswer["close"] };

function comparableRoom(answer: RoomAnswer): ComparableRoom {
  return answer.state === null
    ? { close: answer.close }
    : { tree: readTree(answer.state, { keepIds: false }).tree };
}

/**
 * Two concurrent body-row deletions through two pages' real providers: from a table with one
 * header row and two body rows, the page on `placement[0]` deletes the first body row and the page
 * on `placement[1]` the second, each from the same base state, with each page's frames held until
 * both deletions are made. The second deletion goes out once its process's room holds the first, so
 * that process judges it on a room that lost the first body row already. The pages' frames after
 * the deletions, the editors' repairs among them, are held while the merge is read. `observe` reads
 * the rooms, a fresh load and the API read: through the yjs-state hook on this tree's build, which
 * then releases the held frames and reads the repairs in each room, a fresh load and the API read,
 * and only through a socket and the API on a build that predates the hook.
 */
async function deletions(
  browser: Browser,
  testInfo: TestInfo,
  placement: readonly [DispatchProcess, DispatchProcess],
  observe:
    | { readonly via: "hook" }
    | { readonly via: "socket"; readonly restart: () => Promise<void> }
): Promise<DeletionsOutcome> {
  // Forced past the near-copy check: each run's title differs from the other's by its placement
  // alone, which the server would refuse as a near copy (409 POSSIBLE_DUPLICATE).
  const issue = await createIssue({
    force: true,
    project: "ORDINARY",
    spec: fixture("table").markdown,
    title: `Two body-row deletions on ${placement.join(" and ")}`,
  });
  const id = issue.primary_artifact_id;
  const first = await openOn(browser, placement[0], issue.key, "Left");
  const second = await openOn(browser, placement[1], issue.key, "Left");
  try {
    // The base: the corpus table's one body row, and a second the editor's own table menu adds.
    await placeCaret(first.page, "after", "a");
    await first.page.keyboard.press("ControlOrMeta+/");
    const menu = first.page.getByRole("menu", { exact: true, name: "Edit table" });
    await menu.getByRole("menuitem", { exact: true, name: "Add row below" }).click();
    await first.page.keyboard.type("added");
    await expect(documentEditor(second.page).locator("table").first().locator("tr")).toHaveCount(3);
    await expect
      .poll(() => answeredSince(first.transport, -1), { timeout: 30_000 })
      .toBe("applied");
    const stateOf = async (target: DispatchProcess) =>
      observe.via === "hook"
        ? (await yjsStateOn(target, id)).live
        : (await roomOverSocket(browser, target, id, manifest.version)).state;
    let base: Uint8Array | null = null;
    await expect
      .poll(
        async () => {
          base = await stateOf(placement[0]);
          return base === null ? undefined : tableOf(base)?.rows;
        },
        { message: "the base table has a header row and two body rows", timeout: 30_000 }
      )
      .toEqual(["table_header_row", "table_row", "table_row"]);
    if (base === null) throw new Error("no base state");
    const baseState: Uint8Array = base;
    // Both pages hold that base, and neither sees the other's deletion before it makes its own.
    const baseVector = JSON.stringify(
      [...Y.decodeStateVector(Y.encodeStateVectorFromUpdate(baseState))].sort(
        ([left], [right]) => left - right
      )
    );
    for (const page of [first, second]) {
      await expect
        .poll(
          async () =>
            JSON.stringify(
              [...(await editorMemory(page.page)).state].sort(([left], [right]) => left - right)
            ),
          { message: `the page on ${page.process} holds the base`, timeout: 30_000 }
        )
        .toBe(baseVector);
    }
    for (const page of [first, second]) {
      page.transport.holdClientFrames((frame) => frame.sync === "update" || frame.sync === "step2");
    }
    const deleteRow = (page: OnePage, index: number) =>
      documentEditor(page.page).evaluate((dom, index) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        const state = handle?.view.state as unknown as
          | Record<string, { doc: Y.Doc; type: Y.XmlFragment } | undefined>
          | undefined;
        const sync = state?.["y-sync$"];
        const table = sync?.type
          .toArray()
          .find((node) => (node as Y.XmlElement).nodeName === "table") as Y.XmlElement | undefined;
        if (sync === undefined || table === undefined) throw new Error("no table in the editor");
        sync.doc.transact(() => table.delete(index, 1));
      }, index);
    await deleteRow(first, 1);
    await deleteRow(second, 2);
    const heldDeletion = async (page: OnePage) => {
      let frame: DocumentFrame | undefined;
      await expect
        .poll(
          () => {
            frame = page.transport
              .heldClientFrames()
              .find((held) => held.sync === "update" && held.deletes.length > 0);
            return frame !== undefined;
          },
          { message: `the page on ${page.process} made its deletion, held` }
        )
        .toBe(true);
      if (frame?.update === undefined) throw new Error("no deletion");
      return frame;
    };
    const deletionOne = await heldDeletion(first);
    const deletionTwo = await heldDeletion(second);
    const one = deletionOne.update ?? new Uint8Array();
    const two = deletionTwo.update ?? new Uint8Array();
    // Each deletion alone leaves a table the count rule takes; the two merged leave none.
    const alone = (update: Uint8Array) => {
      const doc = new Y.Doc();
      Y.applyUpdate(doc, baseState);
      Y.applyUpdate(doc, update);
      return Y.encodeStateAsUpdate(doc);
    };
    const oneAlone = alone(one);
    const twoAlone = alone(two);
    expect(tableOf(oneAlone)?.rows, "the first deletion alone leaves one body row").toEqual([
      "table_header_row",
      "table_row",
    ]);
    expect(tableOf(twoAlone)?.rows, "the second deletion alone leaves one body row").toEqual([
      "table_header_row",
      "table_row",
    ]);
    // The poll before the second deletion tells a room that holds the first from one that holds
    // the second by these trees, as it must on one process, where both pages share one room: the
    // first deletion removes the corpus's body row and the second the added one.
    const afterOne = readTree(oneAlone, { keepIds: false }).tree;
    const afterTwo = readTree(twoAlone, { keepIds: false }).tree;
    expect(
      afterOne,
      "the first deletion alone and the second alone leave different tables"
    ).not.toEqual(afterTwo);
    const merged = new Y.Doc();
    Y.applyUpdate(merged, baseState);
    Y.applyUpdate(merged, one);
    Y.applyUpdate(merged, two);
    const mergedState = Y.encodeStateAsUpdate(merged);
    expect(tableOf(mergedState)?.rows, "the merge leaves the header row alone").toEqual([
      "table_header_row",
    ]);

    // Each page sends its deletion and goes on holding what it writes after it. The second page
    // receives the first deletion before it sends its own, and its editor's repair of the merged
    // table is written then, after its deletion: a release of all it holds would send that too.
    const sendDeletion = async (page: OnePage, deletion: DocumentFrame) => {
      await page.transport.sendHeldClientFrames((frame) => frame.index <= deletion.index);
      await expect
        .poll(() => answerStatus(page.transport, deletion.socket, deletion), {
          message: `the server answered the deletion from ${page.process}`,
          timeout: 30_000,
        })
        .toBe(1);
    };
    await sendDeletion(first, deletionOne);
    await expect
      .poll(
        async () => {
          const state = await stateOf(placement[1]);
          return state === null ? undefined : readTree(state, { keepIds: false }).tree;
        },
        {
          message: `Dispatch ${placement[1].toUpperCase()}'s room holds the first deletion and not the second`,
          timeout: 30_000,
        }
      )
      .toEqual(afterOne);
    await sendDeletion(second, deletionTwo);
    // Each page's editor builds the merged table, a header row with no body row, as it stands
    // (`relaxTableContentCheck`), and its table repair (`tableRepairPlugin`, both in
    // packages/proof-editor's `src/table-repair.ts`) then inserts a body row of empty cells after
    // the header row, which the page writes in an Update of its own. The hold keeps that update
    // from the server, so the rooms, the store and the API read hold the bare merge here.
    const outcome: {
      rooms: Record<string, unknown>;
      loads: Record<string, unknown>;
      reads: Record<string, { status: number; body: unknown }>;
    } = { loads: {}, reads: {}, rooms: {} };
    const expected = readTree(mergedState, { keepIds: false }).tree;
    const expectRoomAndLoad = async (
      target: DispatchProcess,
      tree: TreeNode[],
      what: "merge" | "repairs"
    ) => {
      // A process with no page of the document holds no room of it until a read loads one.
      const resident = placement.includes(target);
      await expect
        .poll(
          async () => {
            const { live } = await yjsStateOn(target, id);
            if (live === null) return resident ? undefined : "no room";
            return readTree(live, { keepIds: false }).tree;
          },
          { message: `Dispatch ${target.toUpperCase()}'s room holds the ${what}`, timeout: 30_000 }
        )
        .toEqual(resident ? tree : "no room");
      const { stored } = await yjsStateOn(target, id);
      expect(
        stored === null ? undefined : readTree(stored, { keepIds: false }).tree,
        `a fresh load on ${target.toUpperCase()} holds the ${what}`
      ).toEqual(tree);
      return resident;
    };
    for (const target of ["a", "b"] as const) {
      if (observe.via === "hook") {
        const resident = await expectRoomAndLoad(target, expected, "merge");
        outcome.rooms[target] = resident ? { tree: expected } : "no room";
        outcome.loads[target] = { tree: expected };
      } else {
        // A build without the yjs-state hook answers over a socket: the merge, or the close it
        // gives a document outside the schema, whichever it gives, is what the builds compare.
        let answer: ComparableRoom | undefined;
        await expect
          .poll(
            async () => {
              answer = comparableRoom(await roomOverSocket(browser, target, id, manifest.version));
              return (
                "close" in answer || JSON.stringify(answer) === JSON.stringify({ tree: expected })
              );
            },
            {
              message: `Dispatch ${target.toUpperCase()}'s room took both deletions`,
              timeout: 30_000,
            }
          )
          .toBe(true);
        outcome.rooms[target] = answer;
      }
      const read = await processRequest(target, "GET", `/api/v1/artifacts/${id}/text`);
      outcome.reads[target] = comparableRead(read.status, read.body);
    }
    expect(outcome.reads.a, "the API read is the same through either process").toEqual(
      outcome.reads.b
    );
    for (const page of [first, second]) {
      expectNoServerClose(page, `deletions on ${placement.join(" and ")}`);
      expect(refusalCloses(page.transport)).toEqual([]);
    }
    if (observe.via === "socket") {
      // A fresh load: both processes start again from the store, and each loads the room anew.
      // The restart closes the pages' sockets, so the pages are read before it.
      await observe.restart();
      for (const target of ["a", "b"] as const) {
        outcome.loads[target] = comparableRoom(
          await roomOverSocket(browser, target, id, manifest.version)
        );
      }
    }
    testInfo.annotations.push({
      description: `${first.transport.heldClientFrames().length + second.transport.heldClientFrames().length} frames the pages wrote after the deletions, held while the merge was read`,
      type: `deletions on ${placement.join(" and ")}`,
    });
    if (observe.via === "hook") {
      // The held frames go now, each page's repair among them, and the server takes them as it
      // takes any page update.
      const released: DocumentFrame[] = [];
      for (const [page, deletion, which] of [
        [first, deletionOne, "first"],
        [second, deletionTwo, "second"],
      ] as const) {
        await expect
          .poll(
            () =>
              page.transport
                .heldClientFrames()
                .some((frame) => frame.sync === "update" && frame.index > deletion.index),
            {
              message: `the page that deleted the ${which} body row wrote an Update after its deletion, its editor's repair of the merged table, and the hold keeps it`,
              timeout: 30_000,
            }
          )
          .toBe(true);
        const { dropped, sent } = await page.transport.releaseClientFrames();
        expect(dropped, "no held frame lost its socket").toEqual([]);
        await expect
          .poll(() => statusesOf(page.transport, sent), {
            message: "the server applied each held repair",
            timeout: 30_000,
          })
          .toEqual(sent.map(() => 1));
        expectNoServerClose(page, "the held repairs");
        released.push(...sent);
      }
      // The repairs reach every room: each process's room and a fresh load hold the merge with
      // the released frames applied, not the bare merge, and the API read, which answers a
      // document outside the schema 409 DOC_SCHEMA, answers 200 with its markdown.
      for (const frame of released) {
        if (frame.update !== undefined) Y.applyUpdate(merged, frame.update);
      }
      const repaired = readTree(Y.encodeStateAsUpdate(merged), { keepIds: false }).tree;
      expect(repaired, "the repairs change the merge").not.toEqual(expected);
      for (const target of ["a", "b"] as const) {
        await expectRoomAndLoad(target, repaired, "repairs");
        await expect
          .poll(
            async () => {
              const read = await processRequest(target, "GET", `/api/v1/artifacts/${id}/text`);
              return comparableRead(read.status, read.body);
            },
            {
              message: `the API reads the repaired document on ${target.toUpperCase()}`,
              timeout: 30_000,
            }
          )
          .toEqual({ body: { markdown: expect.any(String) }, status: 200 });
      }
    }
    await attachFrames(testInfo, `deletions-${placement.join("")}-${observe.via}`, first.transport);
    return outcome as DeletionsOutcome;
  } finally {
    await first.context.close();
    await second.context.close();
  }
}

// SLOW(>=2s): two documents, each a base built through the editor's table menu and two deletions
// held and sent through two pages' providers, then read on both processes.
test("two concurrent body-row deletions, from pages on one process and then on two, are each applied with no refusal and no close, and each room, a fresh load and the API read hold their merge", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const one = await deletions(browser, testInfo, ["a", "a"], { via: "hook" });
  const two = await deletions(browser, testInfo, ["a", "b"], { via: "hook" });
  testInfo.annotations.push({ description: JSON.stringify({ one, two }), type: "outcomes" });
});

// SLOW(>=2s): the deletions on both placements twice, on main's build and on this tree's, each
// with a restart of both processes for the fresh load.
test("the two concurrent body-row deletions give what main gives: each room, a fresh load and the API read", async ({
  browser,
}, testInfo) => {
  test.skip(
    mainBinary === undefined || mainBinary === "",
    "DISPATCH_E2E_MAIN_BINARY names no envoy-dispatch built from main to compare with"
  );
  if (mainBinary === undefined) return;
  test.setTimeout(420_000);
  const binary = resolve(fileURLToPath(new URL("../../envoy", import.meta.url)), mainBinary);
  const runOn = async (build: "main" | "head") => {
    const start = async () => {
      if (build === "main") {
        await startProcess("a", { binary });
        await startProcess("b", { binary });
      } else {
        await restoreProcesses();
      }
    };
    const restart = async () => {
      await stopProcess("a");
      await stopProcess("b");
      await start();
    };
    await start();
    testInfo.annotations.push({
      description: JSON.stringify(await servingCommits()),
      type: `serving commits, ${build}`,
    });
    return {
      one: await deletions(browser, testInfo, ["a", "a"], { restart, via: "socket" }),
      two: await deletions(browser, testInfo, ["a", "b"], { restart, via: "socket" }),
    };
  };
  try {
    const main = await runOn("main");
    const head = await runOn("head");
    testInfo.annotations.push({ description: JSON.stringify({ head, main }), type: "outcomes" });
    expect(head, "this build gives what main gives for the same steps").toEqual(main);
  } finally {
    await restoreProcesses();
  }
});

// SLOW(>=2s): two pages on two processes, the retype and its stored answer.
// The editor's `retypeBlock("callout")` lifts the callout out of the ask to the document's top
// level: `ask-content.ts` keeps an ask's strict content rule, so the retype never makes a callout
// inside an ask. This row holds that the retype the editor makes is sent, applied and stored with
// no refusal; the ask's own alphabet is proved in
// `cmd/dispatch/page_update_check_multiprocess_test.go`.
test("the mounted editor's retype of a paragraph inside an ask into a callout is sent, applied and stored with no refusal, and the other page shows it", async ({
  browser,
}, testInfo) => {
  const issue = await createIssue({
    project: "ORDINARY",
    spec: fixture("editor-frames-ask").markdown,
    title: "Retype inside an ask",
  });
  const id = issue.primary_artifact_id;
  const body = "Edit the ask body.";
  const a = await openOn(browser, "a", issue.key, body);
  const b = await openOn(browser, "b", issue.key, body);
  try {
    const handle = await mountedEditorHandle(a.page);
    await placeCaret(a.page, "after", body);
    // placeCaret waited for the selection to land, so one read of its block id is final.
    const blockId = await handle.evaluate((mounted) => mounted.blockIdAtSelection());
    expect(blockId, "the caret stands in the ask's paragraph").not.toBeNull();
    if (blockId === null) return;
    expect(await blockIn(a.page, blockId)).toEqual({ parent: "ask", type: "paragraph" });
    const after = lastFrameIndex(a.transport);
    const retyped = await handle.evaluate(
      (mounted, blockId) => mounted.retypeBlock(blockId, "callout"),
      blockId
    );
    expect(retyped, "retypeBlock(callout) ran").toBe(true);
    expect(await blockIn(a.page, blockId)).toEqual({ parent: "doc", type: "callout" });
    // The page's own update goes out before the server is read.
    await expect
      .poll(
        () =>
          a.transport
            .clientFrames()
            .filter((frame) => frame.index > after && frame.sync === "update").length,
        { message: "the retype sent an update" }
      )
      .toBeGreaterThan(0);
    await expect.poll(() => answeredSince(a.transport, after), { timeout: 30_000 }).toBe("applied");
    await expect
      .poll(() => storedBlock(id, blockId), {
        message: "the callout is stored at the document's top level",
        timeout: 30_000,
      })
      .toEqual({ name: "callout", parent: "doc" });
    await expect.poll(() => blockIn(b.page, blockId)).toEqual({ parent: "doc", type: "callout" });
    expectNoServerClose(a, "the retype");
    expectNoServerClose(b, "the retype");
    await attachFrames(testInfo, "retype", a.transport);
    await handle.dispose();
  } finally {
    await a.context.close();
    await b.context.close();
  }
});

// SLOW(>=2s): a seeded malformed document, read on the other process, then repaired by a page.
test("a stored document outside the schema loads on the other process, and the page's deletion of its invalid block applies and is stored", async ({
  browser,
}, testInfo) => {
  const issue = await createIssue({
    project: "ORDINARY",
    spec: fixture("editor-frames-plain").markdown,
    title: "A stored document outside the schema",
  });
  const id = issue.primary_artifact_id;
  const repairing = await openOn(browser, "a", issue.key, "Edit the plain body.");
  try {
    const after = lastFrameIndex(repairing.transport);
    repairing.transport.holdClientFrames(
      (frame) => frame.index > after && (frame.sync === "update" || frame.sync === "step2")
    );
    // The malformed block: an empty callout at the document's start, written through A's room
    // alone and stored there.
    await injectOutsideSchemaOn("a", id);
    const read = await processRequest("a", "GET", `/api/v1/artifacts/${id}/text`);
    expect(read.status, "the API refuses the document as outside the schema").toBe(409);
    expect(read.body).toContain("DOC_SCHEMA");
    // The other process loads the stored document through the real load path, and it holds the
    // malformed block once Dispatch A has stored it: the hook's write reaches the store through
    // the room's own append, which lingers for its batch (docs/websocket.go,
    // `StoreUpdateContext`), so the hook answers before the store holds it.
    let stored: Uint8Array | null = null;
    await expect
      .poll(
        async () => {
          stored = (await yjsStateOn("b", id)).stored;
          const [head] = stored === null ? [] : readTree(stored).tree;
          return head !== undefined && "name" in head ? [head.name, head.children.length] : head;
        },
        {
          message: "Dispatch B loads the stored history, the empty callout at its head",
          timeout: 30_000,
        }
      )
      .toEqual(["callout", 0]);
    // The page's editor cannot build an empty callout, so as the room relays it, y-prosemirror
    // deletes it from the page's document (`createNodeFromYElement`) and the page never draws it.
    // With no edit of the page's unanswered, that repair goes out in a frame of deletions, held
    // here, and it is how the page deletes the invalid block.
    await expect
      .poll(
        () => repairing.transport.heldClientFrames().some((frame) => frame.deletes.length > 0),
        { message: "the editor's deletion of the callout is held" }
      )
      .toBe(true);
    expect(
      (await yjsStateOn("b", id)).stored,
      "nothing of the deletion is stored yet: the history still starts with the empty callout"
    ).toEqual(stored);
    const { sent } = await repairing.transport.releaseClientFrames();
    expect(sent.length).toBeGreaterThan(0);
    await expect
      .poll(() => answeredSince(repairing.transport, after), { timeout: 30_000 })
      .toBe("applied");
    await expect
      .poll(
        async () => {
          const { stored: now } = await yjsStateOn("b", id);
          const [first] = now === null ? [] : readTree(now).tree;
          return first !== undefined && "name" in first ? first.name : undefined;
        },
        { message: "the stored document no longer starts with the callout", timeout: 30_000 }
      )
      .not.toBe("callout");
    for (const target of ["a", "b"] as const) {
      await expect
        .poll(
          async () => (await processRequest(target, "GET", `/api/v1/artifacts/${id}/text`)).status,
          {
            message: `the API reads the document again on ${target.toUpperCase()}`,
            timeout: 30_000,
          }
        )
        .toBe(200);
    }
    expect(await storedMarkdown(id)).toContain("Edit the plain body.");
    expectNoServerClose(repairing, "the repair");
    await attachFrames(testInfo, "outside-schema", repairing.transport);
  } finally {
    await repairing.context.close();
  }
});

/** Types `words` after `quote` in `page`'s editor and answers the clocks of the page's client the
 *  typing took. */
async function typeAfter(page: OnePage, quote: string, words: string) {
  const before = await editorMemory(page.page);
  const from = before.state.get(before.clientID) ?? 0;
  await placeCaret(page.page, "after", quote);
  await page.page.keyboard.type(words);
  let range: ClientClockRange | undefined;
  await expect
    .poll(
      async () => {
        const memory = await editorMemory(page.page);
        const to = memory.state.get(memory.clientID) ?? 0;
        range = { client: memory.clientID, from, to };
        return to - from;
      },
      { message: `the page made its edit ${words}` }
    )
    .toBeGreaterThanOrEqual(words.length);
  if (range === undefined) throw new Error("no edit");
  return range;
}

/** The text of a process's room, or of a fresh load of the store, of `artifactId`. */
async function textOn(target: DispatchProcess, artifactId: string, which: "live" | "stored") {
  const state = (await yjsStateOn(target, artifactId))[which];
  return state === null ? "" : treeText(state);
}

/** The upstream the proxy sent the last document socket of `artifactId` to. */
async function lastSocketUpstream(artifactId: string): Promise<string | undefined> {
  const response = await fetch(new URL("/_proxy/sockets", baseUrl));
  const sockets = (await response.json()) as ProxiedSocket[];
  return sockets.filter(({ path }) => path.startsWith(`/ws/doc/${artifactId}`)).at(-1)?.upstream;
}

/** Every pending row the page holds now, by key, with the clocks each holds. */
async function pendingRanges(
  page: OnePage,
  artifactId: string,
  ranges: readonly ClientClockRange[]
) {
  const rows = await pendingEditRows(page.page, artifactId);
  return ranges.map((range) => rows.some((row) => updateHolds(row.update, range)));
}

/** In every reconnect row: no refusal, no close the server decided, no unsaved-edit notice. */
async function expectNothingRefused(pages: readonly OnePage[], what: string) {
  for (const page of pages) {
    expect(refusalCloses(page.transport), `${what}: no refusal close`).toEqual([]);
    expectNoStateless(page, what);
    await expect(page.page.getByRole("status", { name: /not saved/u })).toHaveCount(0);
  }
}

// SLOW(>=2s): an edit held unstored on A, the page moved to B with its SyncStep2 held, a dependent
// edit parked there, then the predecessor released.
test("reconnect to a behind room: the page's dependent edit reaches B before its held SyncStep2, parks with no refusal and no close, and lands once the SyncStep2 brings its predecessor", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const issue = await createIssue({
    project: "ORDINARY",
    spec: fixture("editor-frames-plain").markdown,
    title: "Reconnect to a behind room",
  });
  const id = issue.primary_artifact_id;
  const author = await openOn(browser, "a", issue.key, "Edit the plain body.");
  // A page on B keeps B's room resident, behind what A holds unstored.
  const observer = await openOn(browser, "b", issue.key, "Edit the plain body.");
  try {
    // P reaches no process before the page moves: its frames on A's socket are held, so B's
    // room, which the observer keeps resident, lacks an edit the page holds. A persistence hold
    // on A would not keep B behind: A's settlement, armed a settle delay after a page's edit
    // (250 ms, run-server.sh), stores the room's updates whatever holds the room's own append
    // (docs/settlement.go, `commitRepairs`; docs/websocket.go, `StoreUpdateStored`), and B's
    // room catches up to the store before the page reconnects.
    const before = lastSocket(author.transport);
    author.transport.holdClientFrames(
      (frame) => frame.socket === before && frame.sync === "update"
    );
    const p = await typeAfter(author, "Insertion slot.", " P-edit");
    // From here what carries P, and the reconnect's SyncStep2, are held until the landing; U
    // is held only until the page holds all of it, then goes out ahead of them.
    const pOrSyncStep2 = (frame: DocumentFrame) =>
      frame.sync === "step2"
        ? frame.socket > before
        : frame.sync === "update" && carriesClocks(frame, p);
    author.transport.holdClientFrames(pOrSyncStep2);
    await expect
      .poll(
        () =>
          author.transport
            .heldClientFrames()
            .some((frame) => carriesClocks(frame, { ...p, from: p.to - 1 })),
        { message: "P's last frame to A is held" }
      )
      .toBe(true);
    for (const target of ["a", "b"] as const) {
      const { live, stored } = await yjsStateOn(target, id);
      expect(live === null ? "" : treeText(live), `${target}'s room lacks P`).not.toContain(
        "P-edit"
      );
      expect(stored === null ? "" : treeText(stored), "P is not stored").not.toContain("P-edit");
    }
    await expect
      .poll(() => pendingRanges(author, id, [p]), { message: "P waits in the browser's store" })
      .toEqual([true]);

    // The page moves to B: its reconnect's SyncStep2, which carries P, is held.
    await pinContext(author.context, "b");
    await author.transport.sever();
    const reconnected = await admittedSocket(author.transport, before);
    expect(await lastSocketUpstream(id), "the reconnect reached B").toBe("b");
    await expect
      .poll(
        () =>
          author.transport
            .heldClientFrames()
            .some(
              (frame) =>
                frame.socket === reconnected && frame.sync === "step2" && carriesClocks(frame, p)
            ),
        { message: "the reconnect's SyncStep2 carries P, held" }
      )
      .toBe(true);

    // U builds on P, and reaches B first. Its frames are held until the page holds the whole of
    // U, so B meets all of U before P, and a server that refuses U refuses the edit this row
    // measures, rather than a first keystroke while `typeAfter` still reads the editor.
    author.transport.holdClientFrames(
      (frame) => pOrSyncStep2(frame) || (frame.socket === reconnected && frame.sync === "update")
    );
    const u = await typeAfter(author, "P-edit", " U-edit");
    await testInfo.attach("behind-room-ranges", {
      body: JSON.stringify({ p, u }),
      contentType: "application/json",
    });
    const uSent = await author.transport.sendHeldClientFrames(
      (frame) => frame.socket === reconnected && frame.sync === "update" && carriesClocks(frame, u)
    );
    expect(uSent.sent.length, "U's frames went to B ahead of the held SyncStep2").toBeGreaterThan(
      0
    );
    author.transport.holdClientFrames(pOrSyncStep2);
    let uFrame: DocumentFrame | undefined;
    await expect
      .poll(
        () => {
          uFrame = author.transport
            .clientFrames()
            .find(
              (frame) =>
                frame.socket === reconnected && frame.sync === "update" && carriesClocks(frame, u)
            );
          return uFrame !== undefined;
        },
        { message: "U went out on the reconnect" }
      )
      .toBe(true);
    await expect
      .poll(() => answerStatus(author.transport, reconnected, uFrame), {
        message: "B answered U",
        timeout: 30_000,
      })
      .toBeDefined();
    expect(await textOn("b", id, "live"), "U parks on B: its room shows neither").not.toContain(
      "U-edit"
    );
    expect(await pendingRanges(author, id, [u]), "U is still a pending row").toEqual([true]);
    await expectNothingRefused([author, observer], "U parked");
    expectNoServerClose(author, "U parked");

    // The SyncStep2 brings P: U lands, stored and shown on both processes.
    const { dropped, sent } = await author.transport.releaseClientFrames();
    expect(
      dropped.every((frame) => frame.socket === before),
      "P's frames to A went with A's socket"
    ).toBe(true);
    expect(sent.some((frame) => frame.sync === "step2" && carriesClocks(frame, p))).toBe(true);
    for (const target of ["a", "b"] as const) {
      await expect
        .poll(() => textOn(target, id, "live"), {
          message: `${target}'s room has P and U`,
          timeout: 30_000,
        })
        .toContain("P-edit U-edit");
    }
    await expect
      .poll(() => textOn("b", id, "stored"), {
        message: "a fresh load has P and U",
        timeout: 30_000,
      })
      .toContain("P-edit U-edit");
    await expect(documentEditor(observer.page)).toContainText("Insertion slot. P-edit U-edit");
    await expect
      .poll(() => pendingRanges(author, id, [p, u]), { message: "every row retired by its answer" })
      .toEqual([false, false]);
    await expectNothingRefused([author, observer], "P landed");
    expectNoServerClose(author, "P landed");
    expectNoServerClose(observer, "P landed");
    await attachFrames(testInfo, "behind-room", author.transport);
  } finally {
    await author.context.close();
    await observer.context.close();
  }
});

/** How long a row watches a second page, once the author's process applied an edit whose store is
 *  held, for a frame that carries the edit: a relay goes out within milliseconds of the apply
 *  where nothing holds it, and Dispatch sends no socket an edit Postgres does not hold. */
const UNSTORED_WATCH_MS = 2_000;

/** Requires that `page` got no frame carrying any of `range` while `UNSTORED_WATCH_MS` passed. */
async function receivesNothingOf(page: OnePage, range: ClientClockRange, what: string) {
  // No frame carrying the held edit may reach the page: a relay goes out within milliseconds of
  // the apply where nothing holds it, so two seconds would show one.
  await page.page.waitForTimeout(UNSTORED_WATCH_MS);
  expect(
    page.transport.serverFrames().filter((frame) => carriesClocks(frame, range)).length,
    what
  ).toBe(0);
}

/** Kills Dispatch A where the row has not, then starts every process as the run gave it. A row
 *  that holds A's appends (`holdPersistenceOn`) and fails before it kills A leaves them waiting
 *  out the hold, which no request shortens, and every later row's reset waits on them. */
async function endHeldAppends(killed: boolean) {
  if (!killed) {
    await killProcess("a");
    await deregisterKilledProcess("a");
  }
  await restoreProcesses();
}

// SLOW(>=2s): an edit held unstored on A, A killed, and the author's reconnect to B storing it.
test("reconnect after an unstored edit: a second page on A receives nothing of an edit A never stored, gets it once the author's reconnect to B stores it, and its own edit made on it is stored after it", async ({
  browser,
}, testInfo) => {
  const rowMs = 150_000;
  test.setTimeout(rowMs);
  // A's settlement stores what A's room holds whatever the persistence hold says, so A starts
  // again on a settle delay longer than the row, as the paragraph row below does, and P stays
  // unstored until A is killed.
  await startProcess("a", { settleDelayMs: 2 * rowMs });
  const issue = await createIssue({
    project: "ORDINARY",
    spec: fixture("editor-frames-plain").markdown,
    title: "Reconnect after an unstored edit",
  });
  const id = issue.primary_artifact_id;
  const author = await openOn(browser, "a", issue.key, "Edit the plain body.");
  const receiver = await openOn(browser, "a", issue.key, "Edit the plain body.");
  let killed = false;
  try {
    await holdPersistenceOn("a", id, 120);
    const p = await typeAfter(author, "Insertion slot.", " P-edit");
    await expect
      .poll(() => textOn("a", id, "live"), { message: "A's room applied P" })
      .toContain("P-edit");
    await receivesNothingOf(receiver, p, "frames carrying P to the second page while A holds P");
    await expect(documentEditor(receiver.page)).not.toContainText("P-edit");
    expect(await textOn("b", id, "stored"), "P is not stored").not.toContain("P-edit");

    // A dies with P unstored. The author's reconnect waits, so the second page reaches B first,
    // and B, which lacks P, sends it nothing of P.
    author.transport.hold();
    await pinContext(author.context, "b");
    await pinContext(receiver.context, "b");
    const authorBefore = lastSocket(author.transport);
    const receiverBefore = lastSocket(receiver.transport);
    await killProcess("a");
    killed = true;
    await deregisterKilledProcess("a");
    await admittedSocket(receiver.transport, receiverBefore);
    expect(await lastSocketUpstream(id)).toBe("b");
    expect(
      receiver.transport.serverFrames().filter((frame) => carriesClocks(frame, p)).length,
      "frames carrying P to the second page before the author reconnects"
    ).toBe(0);

    // The author reconnects: its SyncStep2 carries P, which B applies and stores, and the second
    // page gets P from B.
    await author.transport.release();
    const reconnected = await admittedSocket(author.transport, authorBefore);
    let step2: DocumentFrame | undefined;
    await expect
      .poll(
        () => {
          step2 = author.transport
            .clientFrames()
            .find((frame) => frame.socket === reconnected && frame.sync === "step2");
          return step2 !== undefined;
        },
        { message: "the author sent its reconnect's SyncStep2" }
      )
      .toBe(true);
    expect(step2 !== undefined && carriesClocks(step2, p), "the author's SyncStep2 carries P").toBe(
      true
    );
    await expect
      .poll(() => answerStatus(author.transport, reconnected, step2), {
        message: "B applied the author's SyncStep2",
        timeout: 30_000,
      })
      .toBe(1);
    await expect
      .poll(() => textOn("b", id, "stored"), { message: "P is stored", timeout: 30_000 })
      .toContain("P-edit");
    await expect(documentEditor(receiver.page)).toContainText("Insertion slot. P-edit");
    await expect
      .poll(() => pendingRanges(author, id, [p]), {
        message: "the author's row retired",
        timeout: 30_000,
      })
      .toEqual([false]);

    // The second page's own edit, made on P, is stored after it.
    const u = await typeAfter(receiver, "P-edit", " U-edit");
    await expect(documentEditor(author.page)).toContainText("P-edit U-edit");
    await expect
      .poll(() => textOn("b", id, "stored"), { message: "U is stored", timeout: 30_000 })
      .toContain("P-edit U-edit");
    await expect
      .poll(() => pendingRanges(receiver, id, [u]), {
        message: "the receiver's row retired",
        timeout: 30_000,
      })
      .toEqual([false]);

    // A starts again, and loads both edits from the store.
    await startProcess("a");
    expect(await textOn("a", id, "stored")).toContain("P-edit U-edit");
    const onA = await openOn(browser, "a", issue.key, "Insertion slot. P-edit U-edit");
    await onA.context.close();
    await expectNothingRefused([author, receiver], "after the kill");
    for (const page of [author, receiver]) {
      for (const close of page.transport.closes().filter((close) => close.by === "server")) {
        expect(close.code, "only the kill closed a socket").not.toBe(DOCUMENT_TOO_LARGE_CLOSE_CODE);
        expect(close.code, "only the kill closed a socket").not.toBe(DOCUMENT_SCHEMA_CLOSE_CODE);
      }
    }
    const markdown = await storedMarkdown(id);
    expect(markdown.match(/P-edit/gu)?.length, "P is stored once").toBe(1);
    expect(markdown.match(/U-edit/gu)?.length, "U is stored once").toBe(1);
    await attachFrames(testInfo, "unstored-edit-receiver", receiver.transport);
  } finally {
    await author.context.close();
    await receiver.context.close();
    await endHeldAppends(killed);
  }
});

// SLOW(>=2s): an offline edit, a reconnect whose SyncStep2 is held, and typing during the hold.
test("typing while a reconnect's SyncStep2 is held: the dependent edit goes out, parks, and is stored once the SyncStep2 is released", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const issue = await createIssue({
    project: "ORDINARY",
    spec: fixture("editor-frames-plain").markdown,
    title: "Typing while SyncStep2 is held",
  });
  const id = issue.primary_artifact_id;
  const page = await openOn(browser, "a", issue.key, "Edit the plain body.");
  try {
    // The reconnect's frames are held from before the sever: P, typed offline, goes out on the
    // reconnect in Update frames of its own (the provider's queue, or the held socket the page
    // already opened: `HocuspocusProviderWebsocket.send`) as well as in the SyncStep2, and either
    // would bring P to A before the SyncStep2 is released.
    const before = lastSocket(page.transport);
    page.transport.holdClientFrames(
      (frame) => frame.socket > before && (frame.sync === "update" || frame.sync === "step2")
    );
    page.transport.hold();
    await page.transport.sever();
    const p = await typeAfter(page, "Insertion slot.", " P-edit");
    await expect
      .poll(() => pendingRanges(page, id, [p]), { message: "P waits in the browser's store" })
      .toEqual([true]);
    // From here only what carries P, and the SyncStep2, is held: U goes out.
    page.transport.holdClientFrames(
      (frame) => frame.socket > before && (frame.sync === "step2" || carriesClocks(frame, p))
    );
    await page.transport.release();
    const reconnected = await admittedSocket(page.transport, before);
    await expect
      .poll(
        () =>
          page.transport
            .heldClientFrames()
            .some(
              (frame) =>
                frame.socket === reconnected && frame.sync === "step2" && carriesClocks(frame, p)
            ),
        { message: "the reconnect's SyncStep2 carries P, held" }
      )
      .toBe(true);
    const u = await typeAfter(page, "P-edit", " U-edit");
    await expect
      .poll(
        () =>
          page.transport
            .clientFrames()
            .some(
              (frame) =>
                frame.socket === reconnected && frame.sync === "update" && carriesClocks(frame, u)
            ),
        { message: "U went out while the SyncStep2 was held" }
      )
      .toBe(true);
    expect(await textOn("a", id, "live"), "the room lacks U, which waits for P").not.toContain(
      "U-edit"
    );
    expect(await pendingRanges(page, id, [p, u])).toEqual([true, true]);
    await expectNothingRefused([page], "U waiting");
    const { sent } = await page.transport.releaseClientFrames();
    expect(sent.some((frame) => carriesClocks(frame, p))).toBe(true);
    await expect
      .poll(() => textOn("b", id, "stored"), { message: "P and U are stored", timeout: 30_000 })
      .toContain("P-edit U-edit");
    await expect
      .poll(() => pendingRanges(page, id, [p, u]), {
        message: "both rows retired by their answers",
        timeout: 30_000,
      })
      .toEqual([false, false]);
    await expectNothingRefused([page], "U landed");
    expectNoServerClose(page, "U landed");
    await attachFrames(testInfo, "typing-held-step2", page.transport);
  } finally {
    await page.context.close();
  }
});

// SLOW(>=2s): A started again on a settle delay longer than the row, a paragraph the author adds
// and removes on A, held unstored, A killed, and the author's reconnect to B, whose SyncStep2
// carries that paragraph and its removal.
test("reconnect after an unstored paragraph added and then deleted: a second page on A receives nothing of it, B applies the author's reconnect SyncStep2 that carries it and its removal, and the second page then holds both and has its own edit stored", async ({
  browser,
}, testInfo) => {
  const rowMs = 150_000;
  test.setTimeout(rowMs);
  // The store lacks the author's paragraph until A is killed only if A's settlement does not store
  // it. The persistence hold below keeps A's own appends of it back, but A's settlement, armed a
  // settle delay after a page's edit (250 ms, run-server.sh), stores every update A's room holds
  // whatever the hold says (docs/settlement.go, `commitRepairs`). A starts again, before the row
  // opens its pages, on a settle delay longer than the whole row, so no settlement of A's runs
  // before the kill.
  await startProcess("a", { settleDelayMs: 2 * rowMs });
  const issue = await createIssue({
    project: "ORDINARY",
    spec: fixture("editor-frames-plain").markdown,
    title: "Reconnect after an unstored deleted paragraph",
  });
  const id = issue.primary_artifact_id;
  const author = await openOn(browser, "a", issue.key, "Edit the plain body.");
  const receiver = await openOn(browser, "a", issue.key, "Edit the plain body.");
  let killed = false;
  try {
    // Hold A's browser appends for 120 s without stopping their application.
    await holdPersistenceOn("a", id, 120);
    // The author adds a paragraph after the insertion slot and removes it: Enter, a letter, then
    // Backspace twice.
    const start = await editorMemory(author.page);
    const from = start.state.get(start.clientID) ?? 0;
    await placeCaret(author.page, "after", "Insertion slot.");
    await author.page.keyboard.press("Enter");
    await author.page.keyboard.type("Q");
    await author.page.keyboard.press("Backspace");
    await author.page.keyboard.press("Backspace");
    let p: ClientClockRange = { client: start.clientID, from, to: from };
    await expect
      .poll(
        async () => {
          const memory = await editorMemory(author.page);
          p = { client: memory.clientID, from, to: memory.state.get(memory.clientID) ?? 0 };
          return p.to - from;
        },
        { message: "the author added a paragraph" }
      )
      .toBeGreaterThan(0);
    await expect
      .poll(
        async () => {
          const { live } = await yjsStateOn("a", id);
          return live !== null && updateHolds(live, p);
        },
        { message: "A's room applied the author's paragraph and its removal" }
      )
      .toBe(true);
    await receivesNothingOf(
      receiver,
      p,
      "frames carrying the author's paragraph to the second page while A holds it"
    );
    expect(
      (await editorMemory(receiver.page)).state.get(p.client) ?? 0,
      "the second page holds nothing of the author's paragraph"
    ).toBeLessThanOrEqual(from);

    // A dies with the paragraph and its removal unstored. The author's reconnect waits, so the
    // second page reaches B first.
    author.transport.hold();
    await pinContext(author.context, "b");
    await pinContext(receiver.context, "b");
    const authorBefore = lastSocket(author.transport);
    const receiverBefore = lastSocket(receiver.transport);
    const { stored } = await yjsStateOn("b", id);
    expect(
      stored !== null && updateHolds(stored, p),
      "a fresh load of the store lacks the author's paragraph before A is killed"
    ).toBe(false);
    await killProcess("a");
    killed = true;
    await deregisterKilledProcess("a");
    await admittedSocket(receiver.transport, receiverBefore);
    expect(await lastSocketUpstream(id)).toBe("b");

    // The author reconnects: its SyncStep2 carries the paragraph and its removal, which B applies
    // and stores, and the second page gets both from B.
    await author.transport.release();
    const reconnected = await admittedSocket(author.transport, authorBefore);
    let step2: DocumentFrame | undefined;
    await expect
      .poll(
        () => {
          step2 = author.transport
            .clientFrames()
            .find((frame) => frame.socket === reconnected && frame.sync === "step2");
          return step2 !== undefined;
        },
        { message: "the author sent its reconnect's SyncStep2" }
      )
      .toBe(true);
    await testInfo.attach("unstored-paragraph-range", {
      body: JSON.stringify({ p }),
      contentType: "application/json",
    });
    expect(
      step2 !== undefined && carriesClocks(step2, p),
      "the author's SyncStep2 carries its paragraph and its removal"
    ).toBe(true);
    await expect
      .poll(() => answerStatus(author.transport, reconnected, step2), {
        message: "B applied the author's SyncStep2",
        timeout: 30_000,
      })
      .toBe(1);
    await expect
      .poll(
        async () => {
          const { stored: now } = await yjsStateOn("b", id);
          return now !== null && updateHolds(now, p);
        },
        { message: "the store holds the author's paragraph and its removal", timeout: 30_000 }
      )
      .toBe(true);
    await expect
      .poll(async () => (await editorMemory(receiver.page)).state.get(p.client) ?? 0, {
        message: "the second page holds the author's paragraph and its removal",
        timeout: 30_000,
      })
      .toBe(p.to);
    await expect(documentEditor(receiver.page)).not.toContainText("Q");
    const u = await typeAfter(receiver, "Insertion slot.", " U-edit");
    await expect
      .poll(() => textOn("b", id, "stored"), { message: "U is stored", timeout: 30_000 })
      .toContain("U-edit");
    await expect
      .poll(() => pendingRanges(receiver, id, [u]), {
        message: "the receiver's row retired",
        timeout: 30_000,
      })
      .toEqual([false]);
    await expectNothingRefused([author, receiver], "after the kill");
  } finally {
    await attachFrames(testInfo, "unstored-paragraph-author", author.transport).catch(() => {});
    await author.context.close();
    await receiver.context.close();
    await endHeldAppends(killed);
  }
});

/** pmdoc's `maxMarkAttrNesting` (packages/envoy/internal/dispatch/pmdoc/nesting.go): how many
 *  arrays and objects one attribute value of a mark may nest inside one another. */
const MARK_ATTR_BOUND = 99;

/** How many arrays and objects `value` nests inside one another: a scalar none, `[]` or `{}` one,
 *  as pmdoc counts them. */
function nesting(value: unknown): number {
  if (typeof value !== "object" || value === null) return 0;
  let deepest = 0;
  for (const item of Array.isArray(value) ? value : Object.values(value)) {
    deepest = Math.max(deepest, nesting(item));
  }
  return deepest + 1;
}

/** A value nesting `depth` arrays and objects inside one another, arrays and objects in turn,
 *  around one string. */
function nestedValue(depth: number): unknown {
  let value: unknown = "innermost";
  for (let level = 0; level < depth; level += 1) {
    value = level % 2 === 0 ? [value] : { in: value };
  }
  return value;
}

/** The attributes of each mark the updates `transport`'s page sent write: y-prosemirror writes a
 *  mark of a text as a format whose value is the mark's attributes (Yjs's ContentFormat). */
function markAttributesSent(transport: DocumentTransport): Record<string, unknown>[] {
  const sent: Record<string, unknown>[] = [];
  for (const frame of transport.clientFrames()) {
    if (frame.update === undefined) continue;
    for (const struct of Y.decodeUpdate(frame.update).structs) {
      if (!(struct instanceof Y.Item) || !(struct.content instanceof Y.ContentFormat)) continue;
      const { value } = struct.content;
      if (typeof value === "object" && value !== null) sent.push(value as Record<string, unknown>);
    }
  }
  return sent;
}

/** Each run of the first code block's text in the tree `state` holds, with the attributes of the
 *  flag over it, or null. */
function codeRuns(state: Uint8Array): (readonly [string, unknown])[] | undefined {
  const find = (nodes: readonly TreeNode[]): Extract<TreeNode, { name: string }> | undefined => {
    for (const node of nodes) {
      if (!("name" in node)) continue;
      if (node.name === "code_block") return node;
      const inside = find(node.children);
      if (inside !== undefined) return inside;
    }
    return undefined;
  };
  return find(readTree(state).tree)?.children.flatMap((child) =>
    "text" in child
      ? child.text.map(
          ({ attributes, insert }) => [String(insert), attributes?.proofFlagged ?? null] as const
        )
      : []
  );
}

// SLOW(>=2s): a page taken offline, its setMarkdown and deletion there, and the reconnect that
// sends and stores both.
// The editor drops each mark it imports that Go's reader refuses (proof-editor's
// `withoutRefusedMarks`), a mark one of whose attributes nests past the bound among them, since
// y-prosemirror writes a mark's attributes to Yjs as they are and the server refuses an update
// that inserts such a mark. A fenced code block's proof metadata carries its marks' attributes as
// JSON; through the page's own editor, `setMarkdown` reads it with no DOM round trip, where a
// paste writes each attribute into the DOM as a string. Both flags' values stand in `id`, an
// attribute the flag declares, since `MarkType.create` keeps no other: the flag at the bound,
// sent and stored, shows the 100-deep value would reach Yjs by the same path with no bound.
test("proof metadata through setMarkdown: a flag whose id nests 100 deep never reaches Yjs, one whose id nests 99 deep is stored, and the page's setMarkdown and deletion, sent on its reconnect, are stored with no refusal and no close", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const issue = await createIssue({
    project: "ORDINARY",
    spec: fixture("editor-frames-plain").markdown,
    title: "Proof metadata through setMarkdown",
  });
  const id = issue.primary_artifact_id;
  const kept = "within the bound";
  const dropped = "past the bound";
  const by = "human:alice";
  const flags = [
    {
      attrs: { by, id: nestedValue(MARK_ATTR_BOUND) },
      from: 0,
      to: kept.length,
      type: "proofFlagged",
    },
    {
      attrs: { by, id: nestedValue(MARK_ATTR_BOUND + 1) },
      from: kept.length + 1,
      to: kept.length + 1 + dropped.length,
      type: "proofFlagged",
    },
  ];
  // As proof-sdk's code-block schema writes the metadata (`encodeMarksForMeta`): `proof:` and the
  // base64 of the JSON array of its marks. This markdown is built here and is not a file of pmdoc's
  // corpus: the corpus holds documents that both readers keep whole, and this one carries a mark
  // the editor drops on import by design.
  const meta = `proof:${Buffer.from(JSON.stringify(flags)).toString("base64")}`;
  const markdown = `${fixture("editor-frames-plain").markdown}\n\`\`\`js ${meta}\n${kept} ${dropped} and plain\n\`\`\`\n`;
  const page = await openOn(browser, "a", issue.key, "Edit the plain body.");
  try {
    // Offline, so the reconnect is what brings the server the code block and its deletion.
    const before = lastSocket(page.transport);
    page.transport.hold();
    await page.transport.sever();
    const handle = await mountedEditorHandle(page.page);
    await handle.evaluate((mounted, markdown) => mounted.setMarkdown(markdown), markdown);
    await handle.dispose();
    const code = documentEditor(page.page).locator("pre");
    await expect(code).toContainText(`${kept} ${dropped} and plain`);
    // Part of the text the dropped flag covered goes; the rest of it stays in the code block.
    await selectTextIn(page.page, code, "past ");
    await page.page.keyboard.press("Backspace");
    await expect(code).toContainText(`${kept} the bound and plain`);
    expect(await textOn("a", id, "live"), "the room lacks the code block").not.toContain(kept);
    await expect
      .poll(async () => (await pendingEditRows(page.page, id)).length, {
        message: "the edits wait in the browser's store",
      })
      .toBeGreaterThan(0);

    await page.transport.release();
    await admittedSocket(page.transport, before);
    await expect
      .poll(
        async () => {
          const { stored } = await yjsStateOn("b", id);
          return stored === null ? undefined : codeRuns(stored);
        },
        {
          message: "a fresh load holds the code block, the flag at the bound alone",
          timeout: 30_000,
        }
      )
      .toEqual([
        [kept, { by, id: nestedValue(MARK_ATTR_BOUND) }],
        [" the bound and plain", null],
      ]);
    await expect
      .poll(async () => (await pendingEditRows(page.page, id)).length, {
        message: "every edit retired by its answer",
        timeout: 30_000,
      })
      .toBe(0);
    const sent = markAttributesSent(page.transport);
    expect(
      sent.some((attrs) => nesting(attrs.id) === MARK_ATTR_BOUND),
      `the page sent the flag whose id nests ${MARK_ATTR_BOUND} deep`
    ).toBe(true);
    expect(
      Math.max(0, ...sent.flatMap((attrs) => Object.values(attrs).map(nesting))),
      `no mark the page sent nests an attribute past ${MARK_ATTR_BOUND}`
    ).toBeLessThanOrEqual(MARK_ATTR_BOUND);
    await expectNothingRefused([page], "the reconnect");
    expectNoServerClose(page, "the reconnect");
    await attachFrames(testInfo, "proof-metadata-set-markdown", page.transport);
  } finally {
    await page.context.close();
  }
});
