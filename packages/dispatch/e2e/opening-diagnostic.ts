import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";

import type {
  OpeningMode as Mode,
  OpeningRecord as RecordLine,
} from "../web/src/lib/opening-diagnostic";

import { nextFrames } from "./frames";
import { iconRail, issueRead, presetToggle } from "./issue-page";
import { expectOpeningLanded } from "./issue-page-g";
import { expect, type Page, type TestInfo } from "./test";

const MODES = [
  "observe",
  "shell-before-first-tree-frame",
  "shell-after-first-tree-frame",
  "reader-move-before-opening",
] as const;


const records = new Map<string, string>();

export async function installOpeningDiagnostic(page: Page, info: TestInfo): Promise<Mode | undefined> {
  const selected = process.env.DISPATCH_OPENING_DIAGNOSTIC;
  if (selected === undefined) return undefined;
  if (!MODES.some((mode) => mode === selected)) {
    throw new Error(`DISPATCH_OPENING_DIAGNOSTIC must be one of ${MODES.join(", ")}`);
  }
  const mode = selected as Mode;
  const output = info.outputPath("opening-diagnostic.jsonl");
  mkdirSync(dirname(output), { recursive: true });
  writeFileSync(output, "");
  records.set(info.testId, output);
  const record = (value: unknown) => {
    const line = JSON.stringify(value);
    appendFileSync(output, `${line}\n`);
    console.log(`OPENING_DIAGNOSTIC ${line}`);
  };
  record({ kind: "input", mode, project: info.project.name, retry: info.retry });
  await page.exposeBinding("__dispatchOpeningRecord", (_source, value: unknown) => record(value));
  await page.addInitScript(() => {
    const nodeIds = new WeakMap<Node, number>();
    let writes = Promise.resolve();
    const lines: RecordLine[] = [];
    let nodeSerial = 0;
    let sequence = 0;
    let phase = "initial-load";
    let mode: Mode = "observe";
    let armed = false;
    let shellGranted = false;
    let frameEnded = false;
    let released = false;
    let releasingShell = false;
    let opening: (() => void) | undefined;
    let shell: (() => void) | undefined;
    const identity = (node: Node | null) => {
      if (node === null) return null;
      let identity = nodeIds.get(node);
      if (identity === undefined) {
        identity = ++nodeSerial;
        nodeIds.set(node, identity);
      }
      const element = node instanceof Element ? node : null;
      return {
        identity,
        connected: node.isConnected,
        id: element?.id,
        name: element?.getAttribute("aria-label"),
        nodeId: element?.closest("[data-node-row]")?.getAttribute("data-node-id"),
        role: element?.getAttribute("role"),
        rowKey: element?.closest("[data-node-row]")?.getAttribute("data-row-key"),
        tag: element?.tagName,
      };
    };
    const describe = (value: unknown): unknown => {
      if (value instanceof Node) return identity(value);
      if (Array.isArray(value)) return value.map(describe);
      if (value !== null && typeof value === "object") {
        return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, describe(item)]));
      }
      return value;
    };
    const note = (kind: string, detail: Record<string, unknown> = {}) => {
      const line: RecordLine = {
        sequence: ++sequence,
        kind,
        phase,
        detail: {
          ...(describe(detail) as Record<string, unknown>),
          active: identity(document.activeElement),
          historyState: describe(history.state),
          href: location.href,
          now: performance.now(),
          queryActivity: window.__dispatchQueryActivity?.(),
          rowIds: [...document.querySelectorAll("[data-node-row]")].map((row) => ({
            identity: identity(row),
            nodeId: row.getAttribute("data-node-id"),
            rowKey: row.getAttribute("data-row-key"),
          })),
        },
      };
      lines.push(line);
      const sink = window.__dispatchOpeningRecord;
      if (sink !== undefined) writes = writes.then(() => sink(line));
    };
    const releaseOpening = () => {
      const run = opening;
      opening = undefined;
      run?.();
    };
    const grantShell = (run: () => void) => {
      releasingShell = true;
      try {
        run();
        shellGranted = true;
      } finally {
        releasingShell = false;
      }
      if (mode === "shell-before-first-tree-frame") releaseOpening();
    };
    window.__dispatchOpeningDiagnostic = {
      note,
      checkpoint: (run) => {
        if (!armed || mode === "observe" || mode === "shell-after-first-tree-frame") return false;
        if (mode === "shell-before-first-tree-frame" && shellGranted) return false;
        if (mode === "reader-move-before-opening" && released) return false;
        opening = run;
        note("diagnostic-opening-checkpoint-held", { mode });
        return true;
      },
      shell: (run) => {
        if (!armed || releasingShell || mode === "observe") return false;
        if (mode !== "shell-after-first-tree-frame" || frameEnded) grantShell(run);
        else {
          shell = run;
          note("diagnostic-shell-held", { mode });
        }
        return true;
      },
      afterFrame: () => {
        if (!armed) return;
        frameEnded = true;
        const run = shell;
        shell = undefined;
        if (run !== undefined) grantShell(run);
      },
      ...{
        arm: (nextMode: Mode, nextPhase: string) => {
          if (opening !== undefined || shell !== undefined) throw new Error("an opening callback is still held");
          mode = nextMode;
          phase = nextPhase;
          armed = true;
          shellGranted = false;
          frameEnded = false;
          released = false;
          note("diagnostic-armed", { mode });
        },
        release: () => {
          released = true;
          note("diagnostic-opening-release", { mode });
          releaseOpening();
        },
        snapshot: () => lines,
        flush: () => writes,
        disarm: () => {
          if (opening !== undefined || shell !== undefined) throw new Error("a framework callback is still held");
          note("diagnostic-disarmed");
          armed = false;
        },
      },
    };
    document.addEventListener("focusin", (event) => note("focusin", { target: event.target }), true);
    document.addEventListener("focusout", (event) => note("focusout", {
      relatedTarget: event.relatedTarget,
      target: event.target,
    }), true);
    for (const type of ["keydown", "pointerdown", "wheel", "touchstart"] as const) {
      window.addEventListener(type, (event) => note("reader-input", {
        key: event instanceof KeyboardEvent ? event.key : undefined,
        target: event.target,
        type,
      }), true);
    }
    window.addEventListener("popstate", () => note("popstate"));
    note("diagnostic-installed");
  });
  const requests = new WeakMap<object, number>();
  let requestSerial = 0;
  page.on("request", (request) => {
    if (!new URL(request.url()).pathname.startsWith("/api/")) return;
    const identity = ++requestSerial;
    requests.set(request, identity);
    record({ kind: "http-request", identity, method: request.method(), url: request.url() });
  });
  page.on("response", (response) => {
    const identity = requests.get(response.request());
    if (identity !== undefined) record({ kind: "http-response", identity, status: response.status(), url: response.url() });
  });
  page.on("requestfinished", (request) => {
    const identity = requests.get(request);
    if (identity !== undefined) record({ kind: "http-finished", identity, url: request.url() });
  });
  page.on("requestfailed", (request) => {
    const identity = requests.get(request);
    if (identity !== undefined) record({ kind: "http-failed", identity, failure: request.failure(), url: request.url() });
  });
  page.on("pageerror", (error) => record({ kind: "pageerror", message: error.message, stack: error.stack }));
  page.on("crash", () => record({ kind: "page-crash" }));
  page.on("close", () => record({ kind: "page-close" }));
  return mode;
}

export async function armOpeningDiagnostic(page: Page, mode: Mode | undefined, phase = "cached-back"): Promise<void> {
  if (mode === undefined) return;
  await page.evaluate(({ mode, phase }) => {
    const hook = window.__dispatchOpeningDiagnostic;
    if (hook?.arm === undefined) throw new Error("the opening diagnostic is not installed");
    hook.arm(mode, phase);
  }, { mode, phase });
}

async function phaseRecords(page: Page, phase: string): Promise<RecordLine[]> {
  return page.evaluate((phase) => {
    const hook = window.__dispatchOpeningDiagnostic;
    if (hook?.snapshot === undefined) throw new Error("the opening diagnostic is not installed");
    return hook.snapshot().filter((line) => line.phase === phase);
  }, phase);
}

export async function readerMoveBeforeOpening(page: Page, mode: Mode | undefined, key: string): Promise<void> {
  if (mode !== "reader-move-before-opening") return;
  await expect.poll(async () => (await phaseRecords(page, "cached-back"))
    .some((line) => line.kind === "diagnostic-opening-checkpoint-held"), {
    message: "the cached Back return never reached its real opening checkpoint",
    timeout: 0,
  }).toBe(true);
  const readerControl = presetToggle(page, "conversation");
  await page.keyboard.press("Shift");
  await readerControl.focus();
  await expect(readerControl).toBeFocused();
  await page.evaluate(() => {
    const hook = window.__dispatchOpeningDiagnostic;
    if (hook?.release === undefined) throw new Error("the opening diagnostic is not installed");
    hook.release();
  });
  await nextFrames(page);
  await expect(readerControl, "late opening took focus after the reader moved").toBeFocused();
  const before = await phaseRecords(page, "cached-back");
  expect(before.some((line) => line.kind === "tree-frame-focused"), "the suppressed opening focused a row").toBe(false);
  expect(before.some((line) => line.kind === "following-abort"), "reader movement did not cancel the old following").toBe(true);
  await iconRail(page).getByRole("link", { exact: true, name: "Dispatch" }).click();
  await expect(page).toHaveURL(/^https?:\/\/[^/]+\/(\?[^/]*)?$/);
  await armOpeningDiagnostic(page, "shell-before-first-tree-frame", "new-navigation");
  await page.goBack();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/conversation$`));
  await issueRead(page);
}

export async function assertOpeningDiagnostic(page: Page, mode: Mode | undefined): Promise<void> {
  if (mode === undefined) return;
  await nextFrames(page);
  await expectOpeningLanded(page);
  const phase = mode === "reader-move-before-opening" ? "new-navigation" : "cached-back";
  const lines = await phaseRecords(page, phase);
  const grants = lines.filter((line) => line.kind === "shell-main-grant");
  const frames = lines.filter((line) => line.kind === "tree-frame-enter");
  const focused = lines.filter((line) => line.kind === "tree-frame-focused");
  if (mode !== "observe") {
    expect(grants, "the navigation did not receive exactly one real shell main grant").toHaveLength(1);
    expect(frames, "the opening did not run its real first-row frame").not.toHaveLength(0);
    const [firstGrant] = grants;
    const [firstFrame] = frames;
    if (firstGrant !== undefined && firstFrame !== undefined) {
      if (mode === "shell-after-first-tree-frame") {
        expect(firstGrant.sequence).toBeGreaterThan(firstFrame.sequence);
      } else {
        expect(firstGrant.sequence).toBeLessThan(firstFrame.sequence);
      }
    }
    expect(focused, "the opening did not focus exactly one first row").toHaveLength(1);
  }
  if (mode === "reader-move-before-opening") {
    const previous = await phaseRecords(page, "cached-back");
    const oldSignal = previous.find((line) => line.kind === "following-start")?.detail.signal;
    const newSignal = lines.find((line) => line.kind === "following-start")?.detail.signal;
    const oldGrant = previous.find((line) => line.kind === "opening-effect")?.detail.grant;
    const newGrant = lines.find((line) => line.kind === "opening-effect")?.detail.grant;
    expect(oldSignal, "the suppressed navigation had no following identity").toBeDefined();
    expect(newSignal, "the new navigation had no following identity").toBeDefined();
    expect(newSignal, "the new navigation reused the cancelled following").not.toBe(oldSignal);
    expect(oldGrant, "the suppressed navigation had no opening identity").toBeDefined();
    expect(newGrant, "the new navigation had no opening identity").toBeDefined();
    expect(newGrant, "the new navigation reused the consumed opening grant").not.toBe(oldGrant);
  }
  await page.evaluate(async () => {
    window.__dispatchOpeningDiagnostic?.disarm?.();
    await window.__dispatchOpeningDiagnostic?.flush?.();
  });
}

export async function attachOpeningDiagnostic(info: TestInfo): Promise<void> {
  const output = records.get(info.testId);
  if (output === undefined) return;
  records.delete(info.testId);
  await info.attach("opening diagnostic", { contentType: "application/x-ndjson", path: output });
}
