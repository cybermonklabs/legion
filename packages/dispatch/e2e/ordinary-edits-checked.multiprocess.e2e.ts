/** @stack real with the page-update check on, what pages ordinarily send is applied and stored
 *  with no refusal: edits of every typed kind from pages on two processes, concurrent body-row
 *  deletions whose merge breaks a count rule, the retype of a paragraph inside an ask, a stored
 *  document already outside the schema, three reconnects with an edit still pending, and a
 *  page's setMarkdown of proof metadata holding a mark nested past the reader's bound, over one
 *  Postgres */
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import { DOCUMENT_TOO_LARGE_CLOSE_CODE } from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { baseUrl, createIssue, createProject } from "./api";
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


interface OnePage {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly transport: DocumentTransport;
  readonly process: DispatchProcess;
}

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

function answeredSince(transport: DocumentTransport, after: number): string {
  const sent = transport
    .clientFrames()
    .filter((frame) => frame.index > after && frame.sync === "update");
  if (sent.length === 0) return "nothing sent";
  const statuses = statusesOf(transport, sent);
  if (statuses.every((status) => status === 1)) return "applied";
  return `answered ${JSON.stringify(statuses)}`;
}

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

function expectNoStateless(page: OnePage, what: string): void {
  expect(
    page.transport.serverFrames().flatMap((frame) => frame.stateless ?? []),
    `${what}: no refusal message`
  ).toEqual([]);
}

function expectNoServerClose(page: OnePage, what: string): void {
  expect(
    page.transport.closes().filter((close) => close.by === "server"),
    `${what}: the server closed no socket of the page on ${page.process}`
  ).toEqual([]);
  expectNoStateless(page, what);
}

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

async function storedBlock(artifactId: string, blockId: string) {
  const { stored } = await yjsStateOn("a", artifactId);
  return stored === null ? undefined : findBlock(readTree(stored).tree, blockId);
}

async function editKind(browser: Browser, kind: string): Promise<string[]> {
  const issue = await kindIssue(kind, { project: "ORDINARY", title: `Ordinary edits of ${kind}` });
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

    if (kind !== "plain" && editorCreates(kind)) {
      const handle = await mountedEditorHandle(a.page);
      let blockId: string | null = null;
      await edit(
        "insert-block",
        a,
        b,
        async () => {
          await placeCaret(a.page, "after", "Insertion slot.");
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

interface DeletionsOutcome {
  readonly rooms: Record<DispatchProcess, unknown>;
  readonly loads: Record<DispatchProcess, unknown>;
  readonly reads: Record<DispatchProcess, { status: number; body: unknown }>;
}

function comparableRead(status: number, body: string): { status: number; body: unknown } {
  if (status !== 200) return { body: { code: /"code":"([^"]+)"/u.exec(body)?.[1] }, status };
  const parsed: unknown = JSON.parse(body);
  const markdown =
    typeof parsed === "object" && parsed !== null && "markdown" in parsed
      ? parsed.markdown
      : undefined;
  return { body: { markdown }, status };
}

type ComparableRoom = { readonly tree: TreeNode[] } | { readonly close: RoomAnswer["close"] };

function comparableRoom(answer: RoomAnswer): ComparableRoom {
  return answer.state === null
    ? { close: answer.close }
    : { tree: readTree(answer.state, { keepIds: false }).tree };
}

async function deletions(
  browser: Browser,
  testInfo: TestInfo,
  placement: readonly [DispatchProcess, DispatchProcess],
  observe:
    | { readonly via: "hook" }
    | { readonly via: "socket"; readonly restart: () => Promise<void> }
): Promise<DeletionsOutcome> {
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
        let answer: ComparableRoom | undefined;
        await expect
          .poll(
            async () => {
              answer = comparableRoom(await roomOverSocket(browser, target, id, manifest.version));
              return "close" in answer;
            },
            {
              message: `Dispatch ${target.toUpperCase()}'s socket of the bare merge, which is outside the schema`,
              timeout: 30_000,
            }
          )
          .toBe(true);
        expect(
          answer,
          `Dispatch ${target.toUpperCase()}'s socket closes the bare merge for being outside the schema`
        ).toEqual({ close: { code: DOCUMENT_SCHEMA_CLOSE_CODE, reason: "DOC_SCHEMA" } });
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
      await observe.restart();
      for (const target of ["a", "b"] as const) {
        outcome.loads[target] = comparableRoom(
          await roomOverSocket(browser, target, id, manifest.version)
        );
        expect(
          outcome.loads[target],
          `Dispatch ${target.toUpperCase()}'s fresh load gives its pre-restart room's answer`
        ).toEqual(outcome.rooms[target]);
        const { stored } = await yjsStateOn(target, id);
        expect(
          stored === null ? undefined : readTree(stored, { keepIds: false }).tree,
          `the store on ${target.toUpperCase()} holds the merge after the restart`
        ).toEqual(expected);
        const reread = await processRequest(target, "GET", `/api/v1/artifacts/${id}/text`);
        expect(
          comparableRead(reread.status, reread.body),
          `Dispatch ${target.toUpperCase()}'s API read after the restart`
        ).toEqual(outcome.reads[target]);
      }
    }
    testInfo.annotations.push({
      description: `${first.transport.heldClientFrames().length + second.transport.heldClientFrames().length} frames the pages wrote after the deletions, held while the merge was read`,
      type: `deletions on ${placement.join(" and ")}`,
    });
    if (observe.via === "hook") {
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
test("two concurrent body-row deletions, from pages on one process and then on two, are each applied with no refusal and no close, and each room, a fresh load and the API read hold their merge", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const one = await deletions(browser, testInfo, ["a", "a"], { via: "hook" });
  const two = await deletions(browser, testInfo, ["a", "b"], { via: "hook" });
  testInfo.annotations.push({ description: JSON.stringify({ one, two }), type: "outcomes" });
});

// SLOW(>=2s): the deletions on both placements, with a restart of both processes for each fresh load.
test("two concurrent body-row deletions remain applied on each room and fresh load after both processes restart", async ({
  browser,
}, testInfo) => {
  test.setTimeout(420_000);
  const restart = async () => {
    await stopProcess("a");
    await stopProcess("b");
    await restoreProcesses();
  };
  try {
    testInfo.annotations.push({
      description: JSON.stringify(await servingCommits()),
      type: "serving commits, head",
    });
    const one = await deletions(browser, testInfo, ["a", "a"], { restart, via: "socket" });
    const two = await deletions(browser, testInfo, ["a", "b"], { restart, via: "socket" });
    testInfo.annotations.push({ description: JSON.stringify({ one, two }), type: "outcomes" });
  } finally {
    await restoreProcesses();
  }
});

// SLOW(>=2s): two pages on two processes, the retype and its stored answer.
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
    await injectOutsideSchemaOn("a", id);
    const read = await processRequest("a", "GET", `/api/v1/artifacts/${id}/text`);
    expect(read.status, "the API refuses the document as outside the schema").toBe(409);
    expect(read.body).toContain("DOC_SCHEMA");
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

async function textOn(target: DispatchProcess, artifactId: string, which: "live" | "stored") {
  const state = (await yjsStateOn(target, artifactId))[which];
  return state === null ? "" : treeText(state);
}

async function lastSocketUpstream(artifactId: string): Promise<string | undefined> {
  const response = await fetch(new URL("/_proxy/sockets", baseUrl));
  const sockets = (await response.json()) as ProxiedSocket[];
  return sockets.filter(({ path }) => path.startsWith(`/ws/doc/${artifactId}`)).at(-1)?.upstream;
}

async function pendingRanges(
  page: OnePage,
  artifactId: string,
  ranges: readonly ClientClockRange[]
) {
  const rows = await pendingEditRows(page.page, artifactId);
  return ranges.map((range) => rows.some((row) => updateHolds(row.update, range)));
}

async function expectNothingRefused(pages: readonly OnePage[], what: string) {
  for (const page of pages) {
    expect(refusalCloses(page.transport), `${what}: no refusal close`).toEqual([]);
    expectNoStateless(page, what);
    await expect(page.page.getByRole("status", { name: /not saved/u })).toHaveCount(0);
  }
}

// SLOW(>=2s): an edit held unstored on A, the page moved to B with its SyncStep2 held, a dependent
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
  const observer = await openOn(browser, "b", issue.key, "Edit the plain body.");
  try {
    const before = lastSocket(author.transport);
    author.transport.holdClientFrames(
      (frame) => frame.socket === before && frame.sync === "update"
    );
    const p = await typeAfter(author, "Insertion slot.", " P-edit");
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

const MARK_ATTR_BOUND = 99;

function nesting(value: unknown): number {
  if (typeof value !== "object" || value === null) return 0;
  let deepest = 0;
  for (const item of Array.isArray(value) ? value : Object.values(value)) {
    deepest = Math.max(deepest, nesting(item));
  }
  return deepest + 1;
}

function nestedValue(depth: number): unknown {
  let value: unknown = "innermost";
  for (let level = 0; level < depth; level += 1) {
    value = level % 2 === 0 ? [value] : { in: value };
  }
  return value;
}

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
  const meta = `proof:${Buffer.from(JSON.stringify(flags)).toString("base64")}`;
  const markdown = `${fixture("editor-frames-plain").markdown}\n\`\`\`js ${meta}\n${kept} ${dropped} and plain\n\`\`\`\n`;
  const page = await openOn(browser, "a", issue.key, "Edit the plain body.");
  try {
    const before = lastSocket(page.transport);
    page.transport.hold();
    await page.transport.sever();
    const handle = await mountedEditorHandle(page.page);
    await handle.evaluate((mounted, markdown) => mounted.setMarkdown(markdown), markdown);
    await handle.dispose();
    const code = documentEditor(page.page).locator("pre");
    await expect(code).toContainText(`${kept} ${dropped} and plain`);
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
