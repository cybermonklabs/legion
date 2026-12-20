/** The real-stack controls run before collecting witness records. They use the harness's normal
 *  settlement delay, real signed-in editors, raw authenticated observers, the stored Yjs history
 *  and fresh reader contexts. No test hook shortens or suspends settlement. Every observation is
 *  attached even if a control fails. The baseline Job runs these named rows first and starts
 *  witness collection only after both pass.
 *
 *  The store-gate control holds the document's lock (`store-gate.ts`) while each page types. Each
 *  page's word reaches its process's room, whose append then waits on the lock, and no observer
 *  receives the word while the store lacks it: Dispatch sends an edit to no socket before
 *  Postgres stores it (INFRA-9179's R4). Once the lock goes, every word reaches every observer,
 *  storage and fresh readers. */

import { mkdir, writeFile } from "node:fs/promises";
import { dirname } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createProject, editArtifact } from "../api";
import { placeCaret } from "../editor";
import type { DispatchProcess } from "../harness-processes";
import type { ProxiedSocket } from "../round-robin-proxy";
import { type Browser, expect, type TestInfo } from "../test";
import type { RealStackControl } from "./cases";
import { expectationOf, holdsWord } from "./judge";
import { openRoomProbe, type RoomProbe } from "./room-probe";
import { writerLogins } from "./run-plan";
import { readStored, sameStored, storedForRecord } from "./shadow";
import {
  holdDocumentLock,
  roomAppendsWaiting,
  type StoreGate,
  UNSTORED_WATCH_MS,
} from "./store-gate";
import {
  awaitAdmission,
  type DocumentPage,
  openDocumentPage,
  pageTree,
  proxiedSockets,
} from "./surfaces";

/** A control reads words as the judge does, including words typed beside existing text. */
function missingWords(tree: DocumentJSON, wanted: readonly string[]): string[] {
  const words = expectationOf(tree).words;
  return wanted.filter((word) => !holdsWord(words, word));
}

export async function runStackControl(
  { browser, testInfo }: { readonly browser: Browser; readonly testInfo: TestInfo },
  control: RealStackControl,
  processes: 1 | 2
): Promise<void> {
  const startedAt = Date.now();
  // Leave time to attach observations and close the lock-holder before Playwright ends the row.
  const deadline = startedAt + testInfo.timeout - 20_000;
  const targets: readonly DispatchProcess[] = processes === 2 ? ["a", "b"] : ["a"];
  const pages = new Map<"A" | "B", DocumentPage>();
  const readers: DocumentPage[] = [];
  const probes: RoomProbe[] = [];
  let gate: StoreGate | undefined;
  let pendingApi: Promise<void> | undefined;
  let apiAnswered = false;
  let apiFailure: string | undefined;
  const observations: Record<string, unknown> = {
    control: control.id,
    processes,
    seed: control.seed,
    startedAt,
  };
  const errors: string[] = [];
  const within = () => Math.max(1_000, Math.min(30_000, deadline - Date.now()));
  try {
    await createProject({ key: "CTRL", name: "Witness controls" });
    const issue = await createIssue(
      {
        force: true,
        project: "CTRL",
        spec: fixture(control.seed).markdown,
        title: `Control ${control.id}`,
      },
      { as: "agent", process: "a" }
    );
    const artifactId = issue.primary_artifact_id;
    observations.issue = issue.key;
    for (const target of targets) {
      probes.push(await openRoomProbe(browser, target, artifactId, "alice"));
    }
    await expect
      .poll(
        () =>
          probes.every(
            (probe) => probe.synced() || probe.failure() !== undefined || probe.closes.length > 0
          ),
        { message: "every raw observer authenticated and synchronized", timeout: within() }
      )
      .toBe(true);
    for (const probe of probes) {
      expect(probe.failure(), `observer ${probe.process}`).toBeUndefined();
      expect(probe.closes, `observer ${probe.process}`).toEqual([]);
      expect(probe.synced(), `observer ${probe.process}`).toBe(true);
      expect(probe.scope(), `observer ${probe.process}`).toBe("read-write");
      expect(missingWords(probe.tree(), control.fixture.words)).toEqual([]);
    }
    // Before opening any editor, each document socket is a raw observer. The proxy log proves
    // which process each observer reached without relying on relative timestamps.
    if (processes === 2) {
      const sockets = (await proxiedSockets()) as ProxiedSocket[];
      observations.observerSockets = sockets;
      expect(
        sockets
          .filter((socket) => socket.path.startsWith(`/ws/doc/${artifactId}`))
          .map((socket) => socket.upstream)
          .sort()
      ).toEqual(["a", "b"]);
    }
    for (const { writer } of control.typed) {
      const opened = await openDocumentPage(browser, {
        issueKey: issue.key,
        label: writer,
        login: writerLogins[writer],
        process: writer === "B" && processes === 2 ? "b" : "a",
      });
      pages.set(writer, opened);
      const admission = await awaitAdmission(opened.wire, within());
      expect(admission.scope).toBe("read-write");
      expect(admission.closed).toBeUndefined();
      expect(missingWords(await pageTree(opened.page), control.fixture.words)).toEqual([]);
    }
    let previous: string | undefined;
    await expect
      .poll(
        async () => {
          const stored = await readStored(artifactId);
          const state = JSON.stringify(storedForRecord(stored));
          stored.doc.destroy();
          const same = state === previous;
          previous = state;
          return same;
        },
        { message: "the opened seed stopped changing in storage", timeout: within() }
      )
      .toBe(true);
    const seed = await readStored(artifactId);
    observations.seedState = storedForRecord(seed);
    if (control.id === "store-gate") {
      gate = await holdDocumentLock(artifactId, deadline);
      observations.gate = gate.events;
      if (control.agent === undefined) throw new Error("the store-gate control names no API word");
      pendingApi = editArtifact(
        artifactId,
        { ops: [{ after: "end", markdown: control.agent, op: "insert" }] },
        { as: "agent", process: "a" }
      ).then(
        () => {
          apiAnswered = true;
        },
        (error: unknown) => {
          apiAnswered = true;
          apiFailure = error instanceof Error ? error.message : String(error);
        }
      );
    }
    for (const { after, word, writer } of control.typed) {
      const page = pages.get(writer);
      if (page === undefined) throw new Error(`no page stands for ${writer}`);
      await placeCaret(page.page, "after", after);
      await page.page.keyboard.type(word);
      // Under the lock no observer receives the word (below), so only the observer control waits.
      if (gate !== undefined) continue;
      const ownProbe = probes.find((probe) => probe.process === page.process);
      if (ownProbe === undefined) throw new Error(`no observer stands on ${page.process}`);
      await expect
        .poll(() => missingWords(ownProbe.tree(), [word]), {
          message: `the local room observer received ${writer}'s word ${word}`,
          timeout: within(),
        })
        .toEqual([]);
    }
    if (gate !== undefined) {
      // Each process a page typed on holds a room append of the document waiting on the lock: the
      // room took the word and cannot store it. No observer may receive a word meanwhile.
      const typed = control.typed.map((entry) => entry.word);
      const rooms = new Set(control.typed.map(({ writer }) => pages.get(writer)?.process)).size;
      await expect
        .poll(() => roomAppendsWaiting(artifactId), {
          message: "a room append of each process a page typed on waits on the held lock",
          timeout: within(),
        })
        .toBeGreaterThanOrEqual(rooms);
      // No observer may receive a typed word while the lock keeps its append from storage; a
      // relay nothing holds arrives in milliseconds, so UNSTORED_WATCH_MS would show one.
      await sleep(UNSTORED_WATCH_MS);
      const received = probes.flatMap((probe) =>
        typed
          .filter((word) => missingWords(probe.tree(), [word]).length === 0)
          .map((word) => `${word} on ${probe.process}`)
      );
      const locked = await readStored(artifactId);
      const storedAtSeed = sameStored(seed, locked);
      observations.underLock = {
        apiAnswered,
        appendsWaiting: await roomAppendsWaiting(artifactId),
        received,
        rooms: probes.map((probe) => ({ process: probe.process, tree: probe.tree() })),
        stored: storedForRecord(locked),
        storedAtSeed,
      };
      locked.doc.destroy();
      expect(received, "words an observer received while the lock held their store").toEqual([]);
      expect(apiAnswered, "the API write must not answer while the document lock is held").toBe(
        false
      );
      expect(storedAtSeed, "the room edits reached storage through the held lock").toBe(true);
      await gate.commit();
      await pendingApi;
      expect(apiFailure, "the API edit after releasing the lock").toBeUndefined();
      expect(apiAnswered).toBe(true);
      observations.apiCompletedAfterRelease = true;
    }
    seed.doc.destroy();
    const wanted = [
      ...control.fixture.words,
      ...control.typed.map((typed) => typed.word),
      ...(control.agent === undefined ? [] : [control.agent]),
    ];
    await expect
      .poll(() => probes.flatMap((probe) => missingWords(probe.tree(), wanted)), {
        message: "every raw observer received every new word",
        timeout: within(),
      })
      .toEqual([]);
    await expect
      .poll(
        async () => {
          const stored = await readStored(artifactId);
          observations.stored = storedForRecord(stored);
          const missing = missingWords(stored.tree, wanted);
          stored.doc.destroy();
          return missing;
        },
        { message: "every editor word and API word reached storage", timeout: within() }
      )
      .toEqual([]);
    for (const target of targets) {
      const reader = await openDocumentPage(browser, {
        issueKey: issue.key,
        label: `fresh-${target}`,
        login: "alice",
        process: target,
      });
      readers.push(reader);
      const admission = await awaitAdmission(reader.wire, within());
      expect(admission.closed).toBeUndefined();
      expect(missingWords(await pageTree(reader.page), wanted)).toEqual([]);
    }
    for (const probe of probes) {
      expect(probe.failure()).toBeUndefined();
      expect(probe.closes).toEqual([]);
      // An observer may send its public schema token and SyncStep1 only. Neither carries content.
      expect(probe.sent.map((entry) => entry.frame.kind)).toEqual(["auth", "sync"]);
      expect(
        probe.sent.flatMap((entry) => (entry.frame.kind === "sync" ? [entry.frame.step] : []))
      ).toEqual(["step1"]);
    }
  } catch (error) {
    errors.push(error instanceof Error ? error.message : String(error));
  } finally {
    await gate?.close();
    await pendingApi;
    observations.apiFailure = apiFailure ?? null;
    observations.observers = probes.map((probe) => ({
      closes: probe.closes,
      failure: probe.failure() ?? null,
      frames: probe.frames,
      handshakes: probe.handshakes,
      process: probe.process,
      scope: probe.scope() ?? null,
      sent: probe.sent,
      tree: probe.tree(),
    }));
    observations.pages = [...pages.values()].map((page) => ({
      frames: page.wire.frames,
      process: page.process,
      writer: page.label,
    }));
    observations.readers = [];
    for (const reader of readers) {
      const tree = await pageTree(reader.page).catch((error: unknown) => {
        errors.push(error instanceof Error ? error.message : String(error));
        return null;
      });
      (observations.readers as unknown[]).push({ process: reader.process, tree });
    }
    observations.errors = errors;
    observations.endedAt = Date.now();
    // Under Playwright's outputDir, e2e/test-results, which a run keeps for every row it ran.
    const path = testInfo.outputPath(`stack-control-${control.id}-${processes}-process.json`);
    await mkdir(dirname(path), { recursive: true });
    await writeFile(path, `${JSON.stringify(observations, null, 2)}\n`);
    await testInfo.attach(`witness control:${control.id}`, {
      contentType: "application/json",
      path,
    });
    await Promise.all([
      ...[...pages.values(), ...readers].map((page) => page.context.close()),
      ...probes.map((probe) => probe.close()),
    ]);
  }
  expect(errors, `witness control:${control.id}`).toEqual([]);
}
