/** @stack real document delete, restore, and retained rows across Dispatch builds. */
import { randomUUID } from "node:crypto";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { writeVarUint, writeVarUint8Array } from "lib0/encoding";
import { createIssue, createIssueArtifact, createProject, getIssueArtifactText } from "./api";
import { sameBuildStoreSuffix } from "./configurations";
import {
  alreadyOpenEditor,
  countZeroEditor,
  deletedReturningTab,
  deleteFlagModes,
  otherCallers,
  restoredReturningTab,
  unknownEventType,
} from "./cross-build-delete-flag";
import { rollback, rollbackPages, rollbackS1Merge } from "./cross-build-delete-rollback";
import { smokeCliDeleteRestore, smokePageDeleteRestore } from "./cross-build-delete-smoke";
import { capableInput, earlierInput, staleEarlierReconnect } from "./cross-build-earlier-page";
import {
  attributedFleet,
  attributedSchema,
  builds,
  capableSocket,
  expectReadOnlyUpdateRefused,
  note,
  type PageScope,
  pageScopeIn,
  paragraphEdit,
  type RegistryRow,
  readInstalledBuilds,
  resetCrossBuild,
  sampleUntil,
  syncedProbe,
  unknown,
} from "./cross-build-test-helpers";
import { threeTexts } from "./cross-build-three-texts";
import {
  binaryB,
  type DispatchProcess,
  dispatchProcesses,
  entryChunkOf,
  webDistOf,
} from "./harness-processes";
import { registeredInstance } from "./process-control";
import { sql } from "./psql";
import { setSafeDeleteSwitches, storedHolds } from "./safe-delete";
import { liveWindowSeconds, manifestNumbers, readLiveFleet } from "./schema-admission";
import { type Browser, expect, test } from "./test";
import { decodeFrame } from "./witness/doc-wire";
import { frameOf, manifestOf, type RoomProbe } from "./witness/room-probe";
import { holdDocumentLock, type StoreGate } from "./witness/store-gate";

test.describe.configure({ timeout: 24_000 });
test.use({ actionTimeout: 15_000, navigationTimeout: 15_000 });

test.beforeEach(resetCrossBuild);

// SLOW(>=2s): two projects and real delete and restore requests at each flag setting.
test(
  "safe delete: flag and capability: flag: off refuses both operations, project limits them, and on permits both projects",
  deleteFlagModes
);

// SLOW(>=2s): an open earlier editor crosses a flag change and two mutations, then reconnects.
test(
  "safe delete: flag and capability: already open: the flag does not reconnect either socket and the earlier page keeps its unsent edits across a delete and restore",
  alreadyOpenEditor
);

// SLOW(>=2s): an offline tab returns after stopping B, and both tabs' HTTP edits are answered.
test(
  `safe delete: flag and capability: returning tab: a page of ${builds.b} that comes back after a delete and a restore is refused its socket and its queued edit 409 EARLIER_PAGE_REFUSED and keeps its saved rows, and a page of ${builds.a} is refused its count-0 edit DOCUMENT_DELETED_SINCE_READ and keeps it`,
  restoredReturningTab
);

// SLOW(>=2s): the earlier tab's text and queued write answers follow its cache window.
test(
  `safe delete: flag and capability: deleted on return: a page of ${builds.b} that comes back to a deleted document reads 410 ARTIFACT_DELETED, is refused its queued edit and keeps its saved rows`,
  deletedReturningTab
);

// SLOW(>=2s): the earlier page loads and connects before its typing reaches Postgres.
test(
  `safe delete: flag and capability: count 0: ${builds.b}'s page stores typing when writable and refuses it when read-only`,
  countZeroEditor
);

// SLOW(>=2s): a real restore, a current page's socket and HTTP edit, and two buildless requests.
test(
  `safe delete: flag and capability: other callers: a page of ${builds.a} and a request with no page build store what they write to a restored document at count 1, and are refused DOCUMENT_DELETED_SINCE_READ at count 0`,
  otherCallers
);

test(
  "safe delete: unknown event type: a page of this tree's build draws an event of a type no build knows as a readable line naming the type in Pins, History and Activity, with no TypeError",
  unknownEventType
);

// SLOW(>=2s): the earlier page types through two document-list refetches and then reloads.
test(
  `safe delete: earlier page keeps its rows: a page of ${builds.b} typing through a delete and a restore gets no 4409 or 4410, keeps each character its document took in a saved row or doc_updates, and doc_updates holds nothing it typed after the delete`,
  earlierInput
);

test("safe delete: a page of S1 or later keeps its rows", capableInput);

// SLOW(>=2s): a restore settles a stored draft before either editor opens its next socket.
test(
  "safe delete: three texts: restore settles text A, keeps offline text B, and stores new text C",
  threeTexts
);

// SLOW(>=2s): both Dispatch processes stop before the previous release checks the migrated database and starts again.
test("safe delete: rollback", rollback);

// SLOW(>=2s): the S1 merge's versions checks the database migrated by Dispatch A.
test("safe delete: S1 merge rollback control", rollbackS1Merge);

// SLOW(>=2s): both directions open writable editors, then resume the offline pages after a delete and restore.
test("safe delete: pages", rollbackPages);

// SLOW(>=2s): a real browser writes and waits for the store, deletes through the dialog, then restores through the deleted page.
test("safe delete: release smoke: page delete and restore", smokePageDeleteRestore);

// SLOW(>=2s): the checkout's CLI makes four separate invocations against the serving build, with its own personal token.
test("safe delete: release smoke: CLI delete and restore", smokeCliDeleteRestore);

// SLOW(>=2s): try the stale socket with the actual earlier text response during the same events.
test(
  "safe delete: earlier page keeps its rows: stale count-0 reconnect after restore stores no typing from after the delete",
  staleEarlierReconnect
);

const crossProcessHeldMs = 8_000;

const crossProcessReleasedMs = 30_000;

const storeProbeBuildSuffix = binaryB === undefined ? sameBuildStoreSuffix : "";

const requiredStoreProbeScope = process.env.DISPATCH_E2E_STORE_PROBE_SCOPE;

interface CrossProcessSample {
  readonly at: number;
  readonly holds: Readonly<Record<string, boolean>>;
  readonly receipts: Readonly<Record<string, readonly boolean[]>>;
  readonly stored: boolean;
}

interface StoreProbeDocument {
  readonly id: string;
  readonly since: number;
}

async function crossProcessDocument(title: string): Promise<StoreProbeDocument> {
  const onA = { process: "a" } as const;
  await createProject({ key: "XP", name: "Cross process" }, onA);
  const issue = await createIssue({ project: "XP", title }, onA);
  const content = `# ${title}\n\nWritten before the edit.\n`;
  const { artifact } = await createIssueArtifact(issue.key, { content, name: title }, onA);
  const { markdown } = await getIssueArtifactText(issue.key, artifact.slug, onA);
  expect(markdown.trimEnd(), "the stored fixture contains a heading and plain text").toBe(
    content.trimEnd()
  );
  return { id: artifact.id, since: 1 };
}

async function readStoreFleet() {
  const entries = dispatchProcesses.map((process) => entryChunkOf(webDistOf(process))).sort();
  await expect
    .poll(
      async () => {
        const read = await sql(
          `select coalesce(b.entry, 'no dashboard build') from server_processes p
           left join dashboard_builds b on b.build = p.dashboard_build
           where p.heartbeat_at > now() - make_interval(secs => ${liveWindowSeconds})`
        );
        return read === "" ? [] : read.split("\n").sort();
      },
      { message: "the live fleet consists of Dispatch A and B" }
    )
    .toEqual(entries);
  const installed = await readInstalledBuilds(
    dispatchProcesses,
    attributedSchema,
    registeredInstance
  ).catch((error: unknown) => unknown(`cannot read the store fixture's builds: ${String(error)}`));
  return { installed, ...(await attributedFleet(installed)) };
}

function registryKey({ instance, commit, schema_version, schema_creatable }: RegistryRow): string {
  return `${instance} ${commit} ${schema_version}/${schema_creatable}`;
}

async function storeSocketQueries(document: StoreProbeDocument) {
  const { installed, fleet, attributed } = await readStoreFleet();
  const writable = {
    version: Math.max(...fleet.map(({ schema_version }) => schema_version)),
    creatable: Math.min(...fleet.map(({ schema_creatable }) => schema_creatable)),
  };
  const native = { a: manifestNumbers(manifestOf("a")), b: manifestNumbers(manifestOf("b")) };
  const nativeScope = {
    a: pageScopeIn(native.a, fleet, document.since),
    b: pageScopeIn(native.b, fleet, document.since),
  };
  const inputs = JSON.stringify({
    installed: installed.map(({ process, instance, commit, pair }) => ({
      process,
      instance,
      commit,
      pair,
    })),
    attributed,
    documentSince: document.since,
    required: requiredStoreProbeScope,
    writable,
    native,
    nativeScope,
  });
  note("store socket schema", inputs);
  expect(pageScopeIn(writable, fleet, document.since), `the raw writer's scope for ${inputs}`).toBe(
    "read-write"
  );
  if (requiredStoreProbeScope !== undefined) {
    for (const process of dispatchProcesses) {
      expect(
        nativeScope[process],
        `the fleet required by this run for ${builds[process]}'s own page`
      ).toBe(requiredStoreProbeScope);
    }
  }
  return {
    writerQuery: {
      ...capableSocket,
      schema_version: String(writable.version),
      schema_creatable: String(writable.creatable),
    },
    nativeScope,
    registry: fleet.map(registryKey).sort(),
  };
}

function storeProbe(
  browser: Browser,
  target: DispatchProcess,
  id: string,
  registry: readonly string[],
  query: Readonly<Record<string, string>>,
  scope: PageScope = "read-write"
): Promise<RoomProbe> {
  return syncedProbe(browser, target, id, query, scope, async () => {
    const live = (await readLiveFleet(sql)).map(registryKey).sort();
    expect(live, `the live registry before the store probe on ${target} opens`).toEqual(registry);
  });
}

async function sendUpdate(
  probe: RoomProbe,
  artifactId: string,
  update: Uint8Array,
  step: "update" | "step2" = "update"
): Promise<void> {
  const frame = frameOf(artifactId, MessageType.Sync, (encoder) => {
    writeVarUint(encoder, step === "update" ? 2 : 1);
    writeVarUint8Array(encoder, update);
  });
  const [page] = probe.context.pages();
  if (page === undefined) throw new Error(`the raw socket on ${probe.process} has no page`);
  await page.evaluate((bytes) => {
    const socket: unknown = Reflect.get(window, "witnessRoomProbe");
    if (!(socket instanceof WebSocket)) throw new Error("the page holds no raw document socket");
    socket.send(new Uint8Array(bytes));
  }, frame);
}

function receiptsOf(probe: RoomProbe): boolean[] {
  return probe.frames.flatMap(({ frame }) => (frame.kind === "sync-status" ? [frame.applied] : []));
}

async function crossProcessSample(
  artifactId: string,
  update: Uint8Array,
  sockets: Readonly<Record<string, RoomProbe>>,
  writers: Readonly<Record<string, RoomProbe>>
): Promise<CrossProcessSample> {
  const at = Date.now();
  const holds = Object.fromEntries(
    Object.entries(sockets).map(([name, probe]) => [name, probe.holds(update)])
  );
  const receipts = Object.fromEntries(
    Object.entries(writers).map(([name, probe]) => [name, receiptsOf(probe)])
  );
  return { at, holds, receipts, stored: await storedHolds(artifactId, update) };
}

function firstReceiptHolding(probe: RoomProbe, update: Uint8Array): number | undefined {
  const doc = new Y.Doc();
  try {
    for (const { at, bytes } of probe.received) {
      const frame = decodeFrame(bytes);
      if (frame.kind !== "sync" || frame.step === "step1") continue;
      Y.applyUpdate(doc, new Uint8Array(Buffer.from(frame.payload.base64, "base64")));
      if (!Y.snapshotContainsUpdate(Y.snapshot(doc), update)) continue;
      if (at === undefined) {
        throw new Error(
          `Chromium did not time the frame that brought E to the socket on ${probe.process}`
        );
      }
      return at;
    }
    return undefined;
  } finally {
    doc.destroy();
  }
}

function heldBeforeStored(
  samples: readonly CrossProcessSample[],
  names: readonly string[]
): CrossProcessSample[] {
  return samples.filter((sample) => !sample.stored && names.some((name) => sample.holds[name]));
}

const readOnlyRefusalMs = crossProcessHeldMs + 8_000;

async function expectNativeUpdateRefused(
  browser: Browser,
  target: DispatchProcess,
  id: string,
  registry: readonly string[],
  witnesses: Readonly<Record<string, RoomProbe>>,
  freshQuery?: Readonly<Record<string, string>>
): Promise<void> {
  const timeout = test.info().timeout;
  if (timeout > 0) test.setTimeout(timeout + readOnlyRefusalMs);
  const own: RoomProbe[] = [];
  let gate: StoreGate | undefined;
  try {
    const sender = await storeProbe(browser, target, id, registry, capableSocket, "readonly");
    own.push(sender);
    const update = paragraphEdit(sender.state(), `Edit R ${randomUUID()}`);
    const held = await holdDocumentLock(id, Date.now() + 60_000);
    gate = held;
    await sendUpdate(sender, id, update);
    const sockets: Record<string, RoomProbe> = { sender, ...witnesses };
    if (freshQuery !== undefined) {
      const freshOnB = await storeProbe(browser, "b", id, registry, freshQuery);
      own.push(freshOnB);
      sockets.freshOnB = freshOnB;
    }
    await expectReadOnlyUpdateRefused({
      process: target,
      observeMs: crossProcessHeldMs,
      sockets,
      receipts: () => receiptsOf(sender),
      release: () => held.commit(),
      sendEmptyStep2: async () => {
        const empty = new Y.Doc();
        try {
          await sendUpdate(sender, id, Y.encodeStateAsUpdate(empty), "step2");
        } finally {
          empty.destroy();
        }
      },
      sample: () => crossProcessSample(id, update, sockets, { sender }),
    });
  } finally {
    await closeStoreProbes(gate, own);
  }
}

async function closeStoreProbes(gate: StoreGate | undefined, opened: readonly RoomProbe[]) {
  const gateClosed = await Promise.allSettled([gate?.close()]);
  const closes = await Promise.allSettled(opened.map((probe) => probe.close()));
  const failures = [...gateClosed, ...closes].flatMap((result) =>
    result.status === "rejected" ? [result.reason] : []
  );
  if (failures.length > 0) throw new AggregateError(failures, "closing the raw store probes");
}

// SLOW(>=2s): four raw sockets, the document's lock held for crossProcessHeldMs, then the wait
test(`safe delete: store across processes: held append: no socket on B receives E before doc_updates holds E${storeProbeBuildSuffix}`, async ({
  browser,
}) => {
  await setSafeDeleteSwitches("b", {});
  const document = await crossProcessDocument("Held append");
  const { id } = document;
  const { writerQuery, nativeScope, registry } = await storeSocketQueries(document);
  const opened: RoomProbe[] = [];
  let gate: StoreGate | undefined;
  try {
    const writer = await storeProbe(browser, "a", id, registry, writerQuery);
    opened.push(writer);
    const capableOnB = await storeProbe(browser, "b", id, registry, writerQuery);
    opened.push(capableOnB);
    const earlierOnB = await storeProbe(browser, "b", id, registry, {}, nativeScope.b);
    opened.push(earlierOnB);
    if (nativeScope.a === "readonly") {
      await expectNativeUpdateRefused(
        browser,
        "a",
        id,
        registry,
        { writer, capableOnB, earlierOnB },
        writerQuery
      );
    } else {
      note("read-only update", `not sent: this fleet admits ${builds.a}'s own page read-write`);
    }
    const edit = paragraphEdit(writer.state(), `Edit E ${randomUUID()}`);
    expect(await storedHolds(id, edit), "doc_updates before E is sent").toBe(false);
    gate = await holdDocumentLock(id, Date.now() + 60_000);
    const sentAt = Date.now();
    await sendUpdate(writer, id, edit);
    const freshOnB = await storeProbe(browser, "b", id, registry, writerQuery);
    opened.push(freshOnB);
    const roomOfBHeldE = freshOnB.holds(edit);
    const onB = { capableOnB, earlierOnB, freshOnB };
    const names = Object.keys(onB);
    const take = () => crossProcessSample(id, edit, onB, { writer });
    const held = await sampleUntil(sentAt + crossProcessHeldMs, take);
    const letGo = Date.now();
    await gate.commit();
    const releasedAt = Date.now();
    const released = await sampleUntil(
      releasedAt + crossProcessReleasedMs,
      take,
      (sample) => sample.stored && names.every((name) => sample.holds[name]),
      25
    );
    await expect
      .poll(
        () => Object.values(onB).every((probe) => probe.received.length >= probe.frames.length),
        {
          message: "Chromium's timed record of every frame each socket on B received",
        }
      )
      .toBe(true);
    const firstOnB = Object.fromEntries(
      Object.entries(onB).map(([name, probe]) => [name, firstReceiptHolding(probe, edit)])
    );
    expect(held.length, "samples while the store was held").toBeGreaterThan(5);
    expect(
      held.filter((sample) => sample.stored),
      "samples in which doc_updates held E while the store was held"
    ).toEqual([]);
    expect(
      heldBeforeStored([...held, ...released], names),
      "no socket on B receives E before doc_updates holds E"
    ).toEqual([]);
    expect(roomOfBHeldE, "B's room, read by a socket opened while E was not stored").toBe(false);
    expect(
      Object.entries(firstOnB).filter(([, at]) => at !== undefined && at < letGo),
      "sockets on B that got a frame holding E before the row let the store go"
    ).toEqual([]);
    expect(
      [...held, ...released].filter(
        (sample) => !sample.stored && (sample.receipts.writer ?? []).length > 0
      ),
      "no receipt on A before doc_updates holds E"
    ).toEqual([]);
    const last = released.at(-1);
    expect(last?.stored, "doc_updates holds E once the store is let go").toBe(true);
    for (const name of names) {
      expect(last?.holds[name], `the socket on B ${name} holds E once it is stored`).toBe(true);
    }
    expect(
      names.filter((name) => firstOnB[name] === undefined),
      "sockets on B whose frames, as Chromium timed them, never brought E"
    ).toEqual([]);
    await expect
      .poll(() => receiptsOf(writer), { message: "the writer on A's answer to E, once stored" })
      .toEqual([true]);
    console.log(
      `safe delete: held append: ${JSON.stringify({ firstOnB, held, letGo, released, releasedAt, roomOfBHeldE, sentAt, writer: receiptsOf(writer) })}`
    );
  } finally {
    await closeStoreProbes(gate, opened);
  }
});

// SLOW(>=2s): three raw sockets, the document's lock held for crossProcessHeldMs, then the wait for
test(`safe delete: store across processes: receipt on B: a socket on B gets no receipt for its edit before doc_updates holds it, and none of 1 when B's append fails${storeProbeBuildSuffix}`, async ({
  browser,
}) => {
  await setSafeDeleteSwitches("b", {});
  const document = await crossProcessDocument("Receipt on B");
  const { id } = document;
  const { writerQuery, nativeScope, registry } = await storeSocketQueries(document);
  const opened: RoomProbe[] = [];
  let gate: StoreGate | undefined;
  let resetFailureHook = false;
  try {
    const replayer = await storeProbe(browser, "b", id, registry, writerQuery);
    opened.push(replayer);
    const capableOnB = await storeProbe(browser, "b", id, registry, writerQuery);
    opened.push(capableOnB);
    const earlierOnB = await storeProbe(browser, "b", id, registry, {}, nativeScope.b);
    opened.push(earlierOnB);
    if (nativeScope.b === "readonly") {
      await expectNativeUpdateRefused(browser, "b", id, registry, {
        replayer,
        capableOnB,
        earlierOnB,
      });
    } else {
      note("read-only update", `not sent: this fleet admits ${builds.b}'s own page read-write`);
    }
    const others = { capableOnB, earlierOnB };
    const names = Object.keys(others);
    const edit = paragraphEdit(replayer.state(), `Edit G ${randomUUID()}`);
    gate = await holdDocumentLock(id, Date.now() + 60_000);
    const sentAt = Date.now();
    await sendUpdate(replayer, id, edit);
    const take = () => crossProcessSample(id, edit, others, { replayer });
    const held = await sampleUntil(sentAt + crossProcessHeldMs, take);
    await gate.commit();
    const releasedAt = Date.now();
    const released = await sampleUntil(
      releasedAt + crossProcessReleasedMs,
      take,
      (sample) =>
        sample.stored &&
        (sample.receipts.replayer ?? []).length > 0 &&
        names.every((name) => sample.holds[name]),
      25
    );
    console.log(
      `safe delete: receipt on B: ${JSON.stringify({ held, released, releasedAt, sentAt })}`
    );
    expect(held.length, "samples while the store was held").toBeGreaterThan(5);
    expect(
      held.filter((sample) => sample.stored),
      "samples in which doc_updates held G while the store was held"
    ).toEqual([]);
    expect(
      [...held, ...released].filter(
        (sample) => !sample.stored && (sample.receipts.replayer ?? []).length > 0
      ),
      "no receipt before doc_updates holds the edit"
    ).toEqual([]);
    expect(
      heldBeforeStored([...held, ...released], names),
      "no other socket on B receives G before doc_updates holds G"
    ).toEqual([]);
    const last = released.at(-1);
    expect(last?.stored, "doc_updates holds G once the store is let go").toBe(true);
    expect(last?.receipts.replayer, "the socket's answer to G, once stored").toEqual([true]);
    for (const name of names) {
      expect(last?.holds[name], `the socket on B ${name} holds G once it is stored`).toBe(true);
    }

    resetFailureHook = true;
    await setSafeDeleteSwitches("b", { fail_next_append: id });
    const failed = paragraphEdit(replayer.state(), `Edit H ${randomUUID()}`);
    const answeredBefore = receiptsOf(replayer).length;
    await sendUpdate(replayer, id, failed);
    for (const [name, probe] of Object.entries({ replayer, ...others })) {
      await expect
        .poll(() => probe.closes.map(({ code }) => code), {
          message: `the socket on B ${name}'s close, once B's append of H failed`,
          timeout: 30_000,
        })
        .toEqual([4412]);
    }
    expect(
      receiptsOf(replayer)
        .slice(answeredBefore)
        .filter((applied) => applied),
      "the socket's answers of 1 after it sent H"
    ).toEqual([]);
    expect(await storedHolds(id, failed), "doc_updates holds H after the failed append").toBe(
      false
    );
    console.log(
      `safe delete: append failed on B: ${JSON.stringify({
        closes: Object.fromEntries(
          Object.entries({ replayer, ...others }).map(([name, probe]) => [
            name,
            probe.closes.map(({ code }) => code),
          ])
        ),
        receipts: receiptsOf(replayer).slice(answeredBefore),
      })}`
    );
  } finally {
    try {
      await closeStoreProbes(gate, opened);
    } finally {
      if (resetFailureHook) await setSafeDeleteSwitches("b", {});
    }
  }
});
