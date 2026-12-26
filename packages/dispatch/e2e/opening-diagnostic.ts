import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";

import type {
  OpeningMode as Mode,
  OpeningRecord as RecordLine,
} from "../web/src/lib/opening-diagnostic";

import { nextFrames } from "./frames";
import { holdRequests } from "./held-press";
import { iconRail, issuePage, issueRead, presetToggle } from "./issue-page";
import { expectOpeningLanded } from "./issue-page-g";
import { expect, type Page, type TestInfo } from "./test";

const MODES = [
  "observe",
  "shell-before-first-tree-frame",
  "shell-after-first-tree-frame",
  "reader-move-before-opening",
  "reader-move-pending-read",
] as const;

const records = new Map<string, string>();

export async function installOpeningDiagnostic(
  page: Page,
  info: TestInfo
): Promise<Mode | undefined> {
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
    let address = "";
    let arrival: unknown;
    let armed = false;
    let shellGranted = false;
    let frameEnded = false;
    let released = false;
    let blocked = false;
    let opening: { run: () => void; detail: Record<string, unknown> } | undefined;
    let shell: { run: () => void; detail: Record<string, unknown> } | undefined;
    const identity = (node: Node | null) => {
      if (node === null) return null;
      let id = nodeIds.get(node);
      if (id === undefined) {
        id = ++nodeSerial;
        nodeIds.set(node, id);
      }
      const element = node instanceof Element ? node : null;
      return {
        identity: id,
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
        return Object.fromEntries(
          Object.entries(value).map(([key, item]) => [key, describe(item)])
        );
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
    const matches = (detail: Record<string, unknown>) =>
      armed &&
      (detail.locationPath ?? detail.address) === address &&
      (arrival === undefined || detail.arrival === arrival);
    const releaseOpening = () => {
      const held = opening;
      opening = undefined;
      if (held !== undefined) {
        note("diagnostic-opening-continuation-run", held.detail);
        held.run();
      }
    };
    const grantShell = (held: { run: () => void; detail: Record<string, unknown> }) => {
      note("diagnostic-shell-run", held.detail);
      held.run();
      shellGranted = true;
      if (mode === "shell-before-first-tree-frame") releaseOpening();
    };
    const releaseAll = () => {
      armed = false;
      released = true;
      const held = shell;
      shell = undefined;
      if (held !== undefined) grantShell(held);
      releaseOpening();
    };
    window.__dispatchOpeningDiagnostic = {
      note: (kind, detail) => {
        note(kind, detail);
        if (kind === "opening-blocked-before-checkpoint" && matches(detail)) {
          blocked = true;
          note("diagnostic-blocked-before-checkpoint", detail);
          const held = shell;
          shell = undefined;
          if (held !== undefined) grantShell(held);
        }
      },
      checkpoint: (run, detail) => {
        if (!matches(detail)) return false;
        arrival ??= detail.arrival;
        blocked = false;
        note("diagnostic-opening-checkpoint-reached", detail);
        if (
          mode === "observe" ||
          mode === "shell-after-first-tree-frame" ||
          mode === "reader-move-pending-read"
        )
          return false;
        if (mode === "shell-before-first-tree-frame" && shellGranted) return false;
        if (mode === "reader-move-before-opening" && released) return false;
        opening = { run, detail };
        note("diagnostic-opening-checkpoint-held", detail);
        return true;
      },
      cancelCheckpoint: (run) => {
        if (opening?.run !== run) return;
        note("diagnostic-opening-checkpoint-cancelled", opening.detail);
        opening = undefined;
      },
      shell: (run, detail) => {
        if (!matches(detail) || mode === "observe" || mode === "reader-move-pending-read")
          return false;
        arrival ??= detail.arrival;
        const held = { run, detail };
        if (mode !== "shell-after-first-tree-frame" || frameEnded || blocked) grantShell(held);
        else {
          shell = held;
          note("diagnostic-shell-held", detail);
        }
        return true;
      },
      afterFrame: (detail) => {
        if (!matches(detail)) return;
        frameEnded = true;
        const held = shell;
        shell = undefined;
        if (held !== undefined) grantShell(held);
      },
      arm: (nextMode, nextPhase, nextAddress) => {
        if (opening !== undefined || shell !== undefined)
          throw new Error("a framework callback is still held");
        mode = nextMode;
        phase = nextPhase;
        address = nextAddress;
        arrival = undefined;
        armed = true;
        shellGranted = false;
        frameEnded = false;
        released = false;
        blocked = false;
        note("diagnostic-armed", { address, mode });
      },
      release: () => {
        released = true;
        note("diagnostic-opening-release", { mode });
        releaseOpening();
      },
      snapshot: () => lines,
      flush: () => writes,
      disarm: () => {
        note("diagnostic-cleanup", {
          openingHeld: opening !== undefined,
          shellHeld: shell !== undefined,
        });
        releaseAll();
        note("diagnostic-disarmed");
      },
    };
    document.addEventListener(
      "focusin",
      (event) => note("focusin", { target: event.target }),
      true
    );
    document.addEventListener(
      "focusout",
      (event) =>
        note("focusout", {
          relatedTarget: event.relatedTarget,
          target: event.target,
        }),
      true
    );
    for (const type of ["keydown", "pointerdown", "wheel", "touchstart"] as const) {
      window.addEventListener(
        type,
        (event) =>
          note("reader-input", {
            key: event instanceof KeyboardEvent ? event.key : undefined,
            target: event.target,
            type,
          }),
        true
      );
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
    if (identity !== undefined)
      record({ kind: "http-response", identity, status: response.status(), url: response.url() });
  });
  page.on("requestfinished", (request) => {
    const identity = requests.get(request);
    if (identity !== undefined) record({ kind: "http-finished", identity, url: request.url() });
  });
  page.on("requestfailed", (request) => {
    const identity = requests.get(request);
    if (identity !== undefined)
      record({ kind: "http-failed", identity, failure: request.failure(), url: request.url() });
  });
  page.on("pageerror", (error) =>
    record({ kind: "pageerror", message: error.message, stack: error.stack })
  );
  page.on("crash", () => record({ kind: "page-crash" }));
  page.on("close", () => record({ kind: "page-close" }));
  return mode;
}

export async function armOpeningDiagnostic(
  page: Page,
  mode: Mode | undefined,
  phase: string,
  address: string
): Promise<void> {
  if (mode === undefined) return;
  await page.evaluate(
    ({ mode, phase, address }) => {
      const hook = window.__dispatchOpeningDiagnostic;
      if (hook?.arm === undefined) throw new Error("the opening diagnostic is not installed");
      hook.arm(mode, phase, address);
    },
    { mode, phase, address }
  );
}

async function phaseRecords(page: Page, phase: string): Promise<RecordLine[]> {
  return page.evaluate((phase) => {
    const hook = window.__dispatchOpeningDiagnostic;
    if (hook?.snapshot === undefined) throw new Error("the opening diagnostic is not installed");
    return hook.snapshot().filter((line) => line.phase === phase);
  }, phase);
}

export async function pendingReadBeforeOpening(
  page: Page,
  mode: Mode | undefined,
  key: string
): Promise<void> {
  if (mode !== "reader-move-pending-read") return;
  await page.goto("/");
  const held = await holdRequests(
    page,
    "GET",
    new RegExp(`/api/v1/issues/${key}/comments(?:\\?|$)`)
  );
  const address = `/issues/${key}/conversation`;
  try {
    await page.goto(address);
    await armOpeningDiagnostic(page, mode, "pending-read", address);
    await expect
      .poll(held.count, { message: "the required comments read was not held", timeout: 0 })
      .toBeGreaterThan(0);
    await page.evaluate(
      (count) =>
        window.__dispatchOpeningDiagnostic?.note("pending-read-request-held", {
          count,
          source: "comments",
        }),
      held.count()
    );
    await expect
      .poll(
        async () =>
          page.evaluate((key) => {
            const lines = window.__dispatchOpeningDiagnostic?.snapshot?.() ?? [];
            return lines.findLast(
              (line) => line.kind === "tree-read-settlement" && line.detail.issue === key
            )?.detail.readsSettled;
          }, key),
        {
          message: "the held real tree read did not leave readsSettled false",
          timeout: 0,
        }
      )
      .toBe(false);
    await expect
      .poll(
        async () =>
          page.evaluate((key) => {
            const lines = window.__dispatchOpeningDiagnostic?.snapshot?.() ?? [];
            const sources = lines.findLast(
              (line) => line.kind === "tree-own-reads" && line.detail.issue === key
            )?.detail.sources;
            return (
              Array.isArray(sources) &&
              sources.some(
                (source) =>
                  source?.source === "comments" &&
                  source.isPending === true &&
                  source.fetchStatus === "fetching"
              )
            );
          }, key),
        {
          message: "the held request was not the pending required comments query",
          timeout: 0,
        }
      )
      .toBe(true);
    const control = presetToggle(page, "conversation");
    await page.keyboard.press("Shift");
    await control.focus();
    await expect(control).toBeFocused();
    await page.evaluate(() =>
      window.__dispatchOpeningDiagnostic?.note("pending-read-reader-moved", {})
    );
  } finally {
    await held.release();
  }
  await page.evaluate(() =>
    window.__dispatchOpeningDiagnostic?.note("pending-read-request-released", {})
  );
  await expect
    .poll(
      async () =>
        (await phaseRecords(page, "pending-read")).some(
          (line) =>
            line.kind === "tree-read-settlement" &&
            line.detail.issue === key &&
            line.detail.readsSettled === true
        ),
      {
        message: "the released real tree read did not settle",
        timeout: 0,
      }
    )
    .toBe(true);
  await expect(issuePage(page), "the pending-read navigation drew no issue page").toHaveCount(1);
  await issueRead(page, address);
  await nextFrames(page);
  await expect(
    presetToggle(page, "conversation"),
    "read settlement stole the reader's focus"
  ).toBeFocused();
  const settled = await phaseRecords(page, "pending-read");
  expect(
    settled.some((line) => line.kind === "tree-frame-focused" && line.detail.focused === true),
    "the cancelled pending-read opening focused a row"
  ).toBe(false);
  const moved = settled.find((line) => line.kind === "pending-read-reader-moved")?.sequence ?? 0;
  expect(
    settled.some((line) => line.sequence > moved && line.kind === "opening-renewed"),
    "read settlement renewed a cancelled opening"
  ).toBe(false);
  await page.evaluate(async () => {
    window.__dispatchOpeningDiagnostic?.note("pending-read-suppression-observed", {});
    window.__dispatchOpeningDiagnostic?.disarm?.();
    await window.__dispatchOpeningDiagnostic?.flush?.();
  });
}

export async function readerMoveBeforeOpening(
  page: Page,
  mode: Mode | undefined,
  key: string
): Promise<void> {
  if (mode !== "reader-move-before-opening") return;
  await expect
    .poll(
      async () => {
        const lines = await phaseRecords(page, "cached-back");
        if (lines.some((line) => line.kind === "diagnostic-opening-checkpoint-held"))
          return "checkpoint-held";
        if (lines.some((line) => line.kind === "diagnostic-blocked-before-checkpoint"))
          return "blocked-before-checkpoint";
        return "waiting";
      },
      {
        message: "the cached Back opening did not reach its real continuation checkpoint",
        timeout: 0,
      }
    )
    .toBe("checkpoint-held");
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
  expect(
    before.some((line) => line.kind === "tree-frame-focused" && line.detail.focused === true),
    "the suppressed opening focused a row"
  ).toBe(false);
  expect(
    before.some((line) => line.kind === "following-abort"),
    "reader movement did not cancel the old following"
  ).toBe(true);
  await page.evaluate(() => window.__dispatchOpeningDiagnostic?.disarm?.());
  await iconRail(page).getByRole("link", { exact: true, name: "Dispatch" }).click();
  await expect(page).toHaveURL(/^https?:\/\/[^/]+\/(\?[^/]*)?$/);
  await armOpeningDiagnostic(
    page,
    "shell-before-first-tree-frame",
    "new-navigation",
    `/issues/${key}/conversation`
  );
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
  const focused = lines.filter(
    (line) => line.kind === "tree-frame-focused" && line.detail.focused === true
  );
  if (mode !== "observe") {
    expect(
      grants,
      "the navigation did not receive exactly one real shell main request execution"
    ).toHaveLength(1);
    expect(frames, "the opening did not run its real first-row frame").not.toHaveLength(0);
    const firstGrant = grants[0];
    const firstFrame = frames[0];
    if (firstGrant !== undefined && firstFrame !== undefined) {
      if (mode === "shell-after-first-tree-frame") {
        expect(firstGrant.sequence).toBeGreaterThan(firstFrame.sequence);
        expect(
          lines.filter(
            (line) => line.kind === "shell-main-owner-answer" && line.detail.taken === true
          ),
          "the late framework main request was not answered by its owner"
        ).toHaveLength(1);
      } else if (mode !== "reader-move-pending-read") {
        expect(firstGrant.sequence).toBeLessThan(firstFrame.sequence);
      }
      expect(firstGrant?.detail.arrival, "shell and tree used different arrival stamps").toBe(
        firstFrame?.detail.arrival
      );
    }
    expect(focused, "the opening did not focus exactly one first row").toHaveLength(1);
  }
  if (mode === "reader-move-before-opening") {
    const previous = await phaseRecords(page, "cached-back");
    const cancelled = previous.find((line) => line.kind === "diagnostic-opening-checkpoint-held");
    const oldSignal = cancelled?.detail.signal;
    const newSignal = focused[0]?.detail.signal;
    const oldGrant = cancelled?.detail.grant;
    const newGrant = focused[0]?.detail.grant;
    expect(oldSignal, "the suppressed navigation had no following identity").toBeDefined();
    expect(newSignal, "the new navigation had no following identity").toBeDefined();
    expect(newSignal, "the new navigation reused the cancelled following").not.toBe(oldSignal);
    expect(oldGrant, "the suppressed navigation had no opening identity").toBeDefined();
    expect(newGrant, "the new navigation had no opening identity").toBeDefined();
    expect(newGrant, "the new navigation reused the consumed opening grant").not.toBe(oldGrant);
  }
  if (mode === "reader-move-pending-read") {
    const previous = await phaseRecords(page, "pending-read");
    const oldGrant = previous.find((line) => line.kind === "opening-terminalize")?.detail.grant;
    const freshGrant = focused[0]?.detail.grant;
    expect(
      previous.some((line) => line.kind === "pending-read-suppression-observed"),
      "the pending-read control never completed"
    ).toBe(true);
    expect(oldGrant, "the pending-read arrival had no cancelled opening identity").toBeDefined();
    expect(freshGrant, "the later navigation had no opening identity").toBeDefined();
    expect(freshGrant, "the later navigation reused its cancelled pending-read opening").not.toBe(
      oldGrant
    );
  }
  await releaseOpeningDiagnostic(page);
}

export async function releaseOpeningDiagnostic(page: Page): Promise<void> {
  if (page.isClosed()) return;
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
