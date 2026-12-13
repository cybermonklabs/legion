import { type ElementHandle, expect, type Locator, type Page, type Request, type Route } from "@playwright/test";
import { assertPublishedCompletionRecord, type CompletionBranch, type CompletionDeclaration, type CompletionRecord, freezeCompletionEvidence, type NativeCheckpoint, type TransitionTuple, validateCompletionRecord } from "./foundation-completion";
import { type HeaderBox, type HeaderReading, type HeaderScenario, type HeaderSurface, type MountedHeader, type RemovedHeaderExecution, expectStableHeader, readHeaderSurface } from "./foundation-state-driver";
import { settledValue } from "./settled";

export interface NativeCase {
  readonly id: string;
  readonly widths: readonly number[];
  readonly completion: CompletionDeclaration;
}

export interface NativeContent {
  readonly id: string;
  readonly place: string;
  readonly node: Locator;
  readonly room: Locator | { readonly unresolved: string };
  readonly present: Readonly<Record<NativeCheckpoint, boolean>>;
  readonly persistentBox?: boolean;
  readonly readable?: true;
}

export interface NativePlacement {
  readonly expectedRoot: HeaderBox;
  readonly inputs: unknown;
}

export interface NativeDomain {
  readonly expected: unknown;
  readonly actual: unknown;
  readonly facts: unknown;
}

export interface NativeWrite {
  readonly completion: "transition";
  readonly tuple: TransitionTuple;
  readonly pattern: string | RegExp;
  readonly method: string;
  readonly subject: {
    readonly id: string;
    readonly surface: { readonly id: string; readonly root: Locator };
    readonly cards: Locator;
    readonly identity: { readonly locator: Locator; readonly attribute: string; readonly expected: string };
    readonly facts: unknown;
  };
  readonly request: { readonly path: string; readonly route: RegExp; readonly body: unknown };
  readonly readback: {
    readonly paths: readonly string[];
    readonly verify: (bodies: readonly unknown[], writeResponse: unknown) => NativeDomain;
  };
  readonly contents: readonly NativeContent[];
  readonly surface: (checkpoint: NativeCheckpoint) => HeaderSurface;
  readonly placement: (checkpoint: NativeCheckpoint, idle: HeaderReading) => Promise<NativePlacement>;
  readonly start: () => Promise<void>;
  readonly pending: () => Promise<void>;
  readonly failed: () => Promise<void>;
  readonly retry: () => Promise<void>;
  readonly retryControl: Locator;
  readonly done: () => Promise<void>;
  readonly focus: {
    readonly owned: { readonly target?: Locator; readonly handoff?: "on-success"; readonly preparePending?: () => Promise<void>; readonly validateNativeOwner?: (owner: ElementHandle<SVGElement | HTMLElement>) => Promise<void> };
    readonly lost: { readonly target: Locator; readonly movedTarget: Locator; readonly movePending: () => Promise<void> };
  };
}

interface NativeIdentity {
  readonly checkpoint: NativeCheckpoint;
  readonly node: string;
  readonly connected: boolean;
  readonly drawn: number;
}

interface NativeParts {
  readonly invariant: readonly { readonly identity: string; readonly box: HeaderBox }[];
  readonly contents: readonly { readonly id: string; readonly place: string; readonly room: HeaderBox; readonly box?: HeaderBox; readonly words?: string; readonly parts?: readonly { readonly identity: string; readonly box: HeaderBox }[] }[];
}

interface NativeExecutionBase {
  readonly completion: "transition";
  readonly key: string;
  readonly width: number;
  readonly state: "idle" | "pending" | "failed" | "done";
  readonly checkpoint: NativeCheckpoint;
  readonly caseId: string;
  readonly branch: CompletionBranch;
  readonly completionRecord: CompletionRecord;
  readonly binding: { readonly subject: string; readonly surface: string; readonly tuple: TransitionTuple; readonly facts: unknown };
  readonly natives: readonly NativeIdentity[];
  readonly variant?: string;
}

export type NativeExecution = NativeExecutionBase & (
  | { readonly observation: "extant"; readonly reading: HeaderReading; readonly parts: NativeParts; readonly placement: NativePlacement; readonly aliases: Readonly<Record<string, string>>; readonly readback?: unknown }
  | { readonly observation: "absent"; readonly pendingWrite: { readonly method: string; readonly url: string; readonly body: unknown; readonly inFlight: true } }
  | { readonly observation: "variant"; readonly variant: string; readonly reading: HeaderReading; readonly aliases: Readonly<Record<string, string>> }
  | { readonly observation: "removed"; readonly receipt: RemovedHeaderExecution["receipt"]; readonly readback: unknown }
);

const issued = new WeakMap<NativeExecution, NativeExecution>();

function validateNativeConsistency(execution: NativeExecution, original: NativeExecution): void {
  validateCompletionRecord(execution.completionRecord);
  expect(execution.completionRecord.declared.mode, "Native transition mode comparison").toBe("transition");
  expect(execution.key, "Native transition caller consistency").toBe(execution.completionRecord.caller);
  expect(execution.binding.tuple, "Native transition explicit tuple applicability").toEqual(execution.completionRecord.transition?.tuple);
  const rule = execution.completionRecord.transition?.states.find((state) => state.checkpoint === execution.checkpoint);
  expect(rule?.drawn, "Native transition anchored drawn-card lifetime").toBe(execution.observation === "absent" ? "absent" : execution.observation === "removed" ? "removed" : "extant");
  if (execution.observation === "absent") {
    expect("reading" in execution, "Pending absence contains no header geometry").toBe(false);
    expect(execution.pendingWrite.inFlight, "Pending absence requires the matching write in flight").toBe(true);
  }
  if (execution.observation === "removed") {
    const receipt = execution.receipt;
    if (original.observation !== "removed") throw new Error("Removed receipt copy changed its observation kind");
    expect(receipt.write.method, "Removed receipt consistency: write method").toBe(original.receipt.write.method);
    expect(receipt.write.url, "Removed receipt consistency: write URL").toBe(original.receipt.write.url);
    expect(receipt.write.status, "Removed receipt consistency: write status").toBe(original.receipt.write.status);
    expect(receipt.caller, "Removed receipt consistency: caller").toBe(execution.key);
    expect(receipt.subject, "Removed receipt consistency: subject").toBe(execution.binding.subject);
    expect(receipt.write.status, "Removed receipt real success").toBeGreaterThanOrEqual(200);
    expect(receipt.write.status, "Removed receipt real success").toBeLessThan(300);
    expect(receipt.readback.actual, "Removed receipt domain readback").toEqual(receipt.readback.expected);
    expect(receipt.readback.server.startedAt, "Removed receipt fresh read chronology").toBeGreaterThanOrEqual(receipt.write.receivedAt);
    expect(receipt.focus.expected, "Removed receipt anchored native focus outcome").toBe(execution.completionRecord.transition?.focus?.[execution.branch].outcome);
    expect("reading" in execution, "Removed receipt contains no header geometry").toBe(false);
  }
  expect(execution, "Native transition consistency: unchanged driver-issued observations").toEqual(original);
}

export function assertDriverNativeExecution(execution: NativeExecution): void {
  assertPublishedCompletionRecord(execution.completionRecord);
  const original = issued.get(execution);
  if (original === undefined) throw new Error("Unpublished native-transition copies cannot replace driver-issued browser evidence");
  validateNativeConsistency(execution, original);
}

export function validateUnpublishedNativeCopy(copy: NativeExecution, original: NativeExecution): void {
  const snapshot = issued.get(original);
  if (snapshot === undefined) throw new Error("Unpublished native validation requires an actual driver-issued observation");
  validateNativeConsistency(copy, snapshot);
}

export function nativeCases(scenario: HeaderScenario, width: number): readonly (NativeCase | undefined)[] {
  if (scenario.completion?.mode !== "transition") {
    expect(scenario.nativeCases, `${scenario.key}: ordinary callers declare no transition cases`).toBeUndefined();
    return [undefined];
  }
  const cases = scenario.nativeCases;
  if (cases === undefined || cases.length === 0) throw new Error(`${scenario.key}: missing explicit native host/disclosure cases`);
  expect(new Set(cases.map((entry) => entry.id)).size, `${scenario.key}: unique transition cases`).toBe(cases.length);
  const applicable = cases.filter((entry) => entry.widths.includes(width));
  expect(applicable.length, `${scenario.key} ${width}px: explicit tuple applicability`).toBeGreaterThan(0);
  return applicable;
}

export function expectNativeBox(actual: HeaderBox, expected: HeaderBox, label: string): void {
  for (const dimension of ["x", "y", "width", "height"] as const) {
    expect(Number.isFinite(actual[dimension]), `${label}: finite actual ${dimension}`).toBe(true);
    expect(Math.abs(actual[dimension] - expected[dimension]), `${label}: ${dimension} actual=${actual[dimension]} expected=${expected[dimension]}`).toBeLessThanOrEqual(1);
  }
  expect(actual.width, `${label}: positive actual width`).toBeGreaterThan(0);
  expect(actual.height, `${label}: positive actual height`).toBeGreaterThan(0);
}

export async function nativeBox(locator: Locator, label: string): Promise<HeaderBox> {
  await expect(locator, `${label}: exactly one actual part`).toHaveCount(1);
  await expect(locator, `${label}: actual part is drawn`).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null || box.width <= 0 || box.height <= 0) throw new Error(`${label}: no positive native border box`);
  return box;
}

export async function expectReadableNativeContent(locator: Locator, label: string): Promise<void> {
  await expect(locator, `${label}: present in the actual reader viewport`).toBeInViewport();
  expect(await locator.evaluate((element) => {
    for (let node: Element | null = element; node !== null; node = node.parentElement) {
      const style = getComputedStyle(node);
      if (style.visibility !== "visible" || Number(style.opacity) === 0) return false;
    }
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    let fragments = 0;
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if ((node.textContent ?? "").trim() === "") continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const box of range.getClientRects()) {
        if (box.width <= 0 || box.height <= 0 || box.x < 0 || box.y < 0 || box.right > innerWidth || box.bottom > innerHeight) return false;
        const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
        if (hit === null || !element.contains(hit)) return false;
        fragments++;
      }
    }
    return fragments > 0;
  }), `${label}: all refusal/recovery words are readable and not covered`).toBe(true);
}

async function readNativeParts(root: Locator, contents: readonly NativeContent[], checkpoint: NativeCheckpoint): Promise<NativeParts> {
  const rootBox = await nativeBox(root, "Native full-card root");
  const relative = (box: HeaderBox): HeaderBox => ({ ...box, x: box.x - rootBox.x, y: box.y - rootBox.y });
  const readings: NativeParts["contents"][number][] = [];
  const excluded: ElementHandle<SVGElement | HTMLElement>[] = [];
  try {
    for (const content of contents) {
      if ("unresolved" in content.room)
        throw new Error(`Source-local content reservation is unresolved for ${content.id}: ${content.room.unresolved}`);
      const room = relative(await nativeBox(content.room, `Native content room ${content.id}`));
      if (!content.present[checkpoint]) {
        await expect(content.node, `Source-listed removed content ${content.id} is absent`).toHaveCount(0);
        readings.push({ id: content.id, place: content.place, room });
        continue;
      }
      const box = relative(await nativeBox(content.node, `Native content ${content.id}`));
      expect(box.x, `${content.id}: inside its room left`).toBeGreaterThanOrEqual(room.x - 1);
      expect(box.y, `${content.id}: inside its room top`).toBeGreaterThanOrEqual(room.y - 1);
      expect(box.x + box.width, `${content.id}: inside its room right`).toBeLessThanOrEqual(room.x + room.width + 1);
      expect(box.y + box.height, `${content.id}: inside its room bottom`).toBeLessThanOrEqual(room.y + room.height + 1);
      if (content.readable) await expectReadableNativeContent(content.node, content.id);
      const rootHandle = await root.elementHandle();
      if (rootHandle === null) throw new Error("Changed content has no actual native root");
      const parts = await content.node.evaluate((element, root) => {
        const origin = root.getBoundingClientRect();
        const result: { identity: string; box: HeaderBox }[] = [];
        const append = (identity: string, rect: DOMRect) => {
          if (![rect.x, rect.y, rect.width, rect.height].every(Number.isFinite) || rect.width <= 0 || rect.height <= 0)
            throw new Error(`Added/changed content ${identity} has no positive finite native rectangle`);
          result.push({ identity, box: { x: rect.x - origin.x, y: rect.y - origin.y, width: rect.width, height: rect.height } });
        };
        const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const words = (node.textContent ?? "").replace(/\s+/gu, " ").trim();
          if (words === "") continue;
          const range = document.createRange();
          range.selectNodeContents(node);
          for (const [index, rect] of [...range.getClientRects()].entries()) append(`text:${words}:${index}`, rect);
        }
        for (const control of element.querySelectorAll('button,a[href],input,textarea,select,[tabindex]'))
          append(`control:${control.tagName}:${control.getAttribute("aria-label") ?? control.textContent ?? ""}`, control.getBoundingClientRect());
        return result;
      }, rootHandle);
      await rootHandle.dispose();
      for (const part of parts) {
        expect(part.box.x, `${content.id}: actual added part stays in its room left`).toBeGreaterThanOrEqual(room.x - 1);
        expect(part.box.y, `${content.id}: actual added part stays in its room top`).toBeGreaterThanOrEqual(room.y - 1);
        expect(part.box.x + part.box.width, `${content.id}: actual added part stays in its room right`).toBeLessThanOrEqual(room.x + room.width + 1);
        expect(part.box.y + part.box.height, `${content.id}: actual added part stays in its room bottom`).toBeLessThanOrEqual(room.y + room.height + 1);
      }
      readings.push({ id: content.id, place: content.place, room, box, parts, words: (await content.node.innerText()).replace(/\s+/gu, " ").trim() });
      const handle = await content.node.elementHandle();
      if (handle === null) throw new Error(`Missing actual content node ${content.id}`);
      excluded.push(handle);
    }
    const invariant = await root.evaluate((root, excluded) => {
      const rootBox = root.getBoundingClientRect();
      const result: { identity: string; box: HeaderBox }[] = [];
      const omitted = (node: Node) => excluded.some((element) => element.contains(node));
      const rect = (box: DOMRect): HeaderBox => ({ x: box.x - rootBox.x, y: box.y - rootBox.y, width: box.width, height: box.height });
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const words = (node.textContent ?? "").replace(/\s+/gu, " ").trim();
        if (words === "" || omitted(node)) continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        const boxes = [...range.getClientRects()].filter((box) => box.width > 0 && box.height > 0);
        for (const [index, box] of boxes.entries()) result.push({ identity: `text:${words}:${index}`, box: rect(box) });
      }
      for (const control of root.querySelectorAll<HTMLElement>('button,a[href],input,textarea,select,[tabindex]')) {
        if (omitted(control) || control.getClientRects().length === 0) continue;
        const box = control.getBoundingClientRect();
        if (box.width <= 0 || box.height <= 0) continue;
        result.push({ identity: `control:${control.tagName}:${control.getAttribute("aria-label") ?? ""}:${control.getAttribute("href") ?? ""}:${control.textContent?.replace(/\s+/gu, " ").trim() ?? ""}`, box: rect(box) });
      }
      return result;
    }, excluded);
    return { invariant, contents: readings };
  } finally {
    await Promise.all(excluded.map((node) => node.dispose()));
  }
}

function compareNativeParts(before: NativeParts, after: NativeParts, contents: readonly NativeContent[], label: string): void {
  expect(after.invariant.map((part) => part.identity), `${label}: preserve every unaffected text fragment/control and its order`).toEqual(before.invariant.map((part) => part.identity));
  for (const [index, part] of before.invariant.entries()) {
    const next = after.invariant[index];
    if (next === undefined) throw new Error(`${label}: missing invariant part ${part.identity}`);
    expectNativeBox(next.box, part.box, `${label}: root-relative ${part.identity}`);
  }
  for (const content of contents) {
    const previous = before.contents.find((part) => part.id === content.id);
    const next = after.contents.find((part) => part.id === content.id);
    if (previous === undefined || next === undefined) throw new Error(`${label}: missing content room ${content.id}`);
    expectNativeBox(next.room, previous.room, `${label}: designed content room ${content.id}`);
    if (content.persistentBox && previous.box !== undefined && next.box !== undefined)
      expectNativeBox(next.box, previous.box, `${label}: persisting changed-content control ${content.id}`);
  }
}

export async function driveNativeScenario(
  page: Page, scenario: HeaderScenario, mounted: MountedHeader, write: NativeWrite,
  record: CompletionRecord, width: number, selected: NativeCase, branch: CompletionBranch,
  observe: (execution: NativeExecution) => Promise<void>
): Promise<void> {
  const support = record.transition;
  if (support === undefined) throw new Error(`${scenario.key}: no source-bound transition support`);
  expect(support.widths, `${scenario.key}: explicit host/width applicability`).toContain(width);
  expect(write.tuple, `${scenario.key}: pre-run host/disclosure/operation binding`).toEqual(support.tuple);
  expect(write.contents.map(({ id, place, readable }) => ({ id, place, readable })),
    "Native content exceptions are the exact pre-bound card-content source list; runtime discovery cannot expand it"
  ).toEqual(support.contents.filter((content) => content.scope === "card").map(({ id, place, readable }) => ({ id, place, readable })));
  const binding = freezeCompletionEvidence({ subject: write.subject.id, surface: write.subject.surface.id, tuple: write.tuple, facts: structuredClone(write.subject.facts) });
  expect(binding.subject.trim(), "Native original subject is bound before execution").not.toBe("");
  const surface = await write.subject.surface.root.elementHandle();
  if (surface === null) throw new Error(`${scenario.key}: original-root validation: no full surface`);
  await expect(write.subject.surface.root, "Native unique full surface").toHaveCount(1);
  const nodes = new Map<string, ElementHandle<SVGElement | HTMLElement>>();
  const natives: NativeIdentity[] = [];
  const context = (checkpoint: NativeCheckpoint): NativeExecutionBase => ({
    completion: "transition", key: scenario.key, width,
    state: checkpoint === "rollback" ? "failed" : checkpoint === "retry" ? "pending" : checkpoint,
    checkpoint, caseId: selected.id, branch, completionRecord: record, binding,
    natives: natives.map((entry) => ({ ...entry })),
  });
  const publish = async (execution: NativeExecution): Promise<void> => {
    freezeCompletionEvidence(execution);
    issued.set(execution, freezeCompletionEvidence(structuredClone(execution)));
    assertDriverNativeExecution(execution);
    await observe(execution);
  };
  const capture = async (checkpoint: NativeCheckpoint): Promise<void> => {
    const rule = support.states.find((entry) => entry.checkpoint === checkpoint);
    if (rule === undefined) throw new Error(`${scenario.key}: state/anchor support missing ${checkpoint}`);
    expect(await surface.evaluate((node) => node.isConnected), "Native full surface remains connected").toBe(true);
    expect(await write.subject.surface.root.evaluate((node, original) => node === original, surface), "Native full surface cannot be replaced to evade uniqueness").toBe(true);
    const drawn = rule.drawn === "extant" ? 1 : 0;
    await expect(write.subject.cards, `${scenario.key} ${checkpoint}: full-surface unique subject drawing`).toHaveCount(drawn);
    if (drawn === 0) {
      const previous = nodes.get(rule.native);
      if (previous === undefined) throw new Error(`${scenario.key}: absence has no captured initiating native card`);
      expect(await previous.evaluate((node) => node.isConnected), "Anchored absence disconnects its captured initiating native card").toBe(false);
      natives.push({ checkpoint, node: rule.native, connected: false, drawn });
      return;
    }
    const root = write.surface(checkpoint).root;
    await expect(root, `${scenario.key}: actual current subject root`).toHaveCount(1);
    const currentRoot = await root.elementHandle();
    if (currentRoot === null) throw new Error(`${scenario.key}: original-root validation has no current native card`);
    expect(await write.subject.cards.evaluate((node, root) => node === root, currentRoot), "Subject lookup and measured root identify the same current native card").toBe(true);
    await expect(write.subject.identity.locator, "Native logical identity is preserved").toHaveAttribute(write.subject.identity.attribute, write.subject.identity.expected);
    const existing = nodes.get(rule.native);
    if (existing !== undefined) {
      expect(await existing.evaluate((node) => node.isConnected), `${checkpoint}: retained native identity`).toBe(true);
      expect(await root.evaluate((node, previous) => node === previous, existing), `${checkpoint}: native retention cannot borrow a replacement`).toBe(true);
      await currentRoot.dispose();
    } else {
      for (const [id, previous] of nodes) {
        expect(await previous.evaluate((node) => node.isConnected), `${checkpoint}: prior native ${id} disconnects on this source-declared remount`).toBe(false);
      }
      nodes.set(rule.native, currentRoot);
    }
    natives.push({ checkpoint, node: rule.native, connected: true, drawn });
  };
  let idle!: HeaderReading;
  let idleParts!: NativeParts;
  let lastReading: HeaderReading | undefined;
  let lastPlacement: "origin" | "destination" | "absent" | undefined;
  const extant = async (checkpoint: NativeCheckpoint, readback?: unknown): Promise<void> => {
    await capture(checkpoint);
    const state = checkpoint === "retry" ? "pending" : checkpoint === "rollback" ? "failed" : checkpoint;
    await mounted.assertState?.(state);
    const reading = await settledValue(`${scenario.key} ${checkpoint} ${width}px native geometry`, () => readHeaderSurface(write.surface(checkpoint), `${scenario.key} ${checkpoint} ${width}px`));
    expect(reading.viewportWidth, "Native actual viewport").toBe(width);
    if (checkpoint === "idle") idle = reading;
    const placement = await write.placement(checkpoint, idle);
    expectNativeBox(reading.absoluteRoot, placement.expectedRoot, `${scenario.key} ${checkpoint}: independent root placement`);
    expect(Math.abs(reading.absoluteRoot.width - idle.absoluteRoot.width), "Native fixed root width; no destination normalization").toBeLessThanOrEqual(1);
    const parts = await readNativeParts(write.surface(checkpoint).root, write.contents, checkpoint);
    if (checkpoint === "idle") idleParts = parts;
    else {
      expectStableHeader(idle, reading, `${scenario.key} ${checkpoint}: root-relative header geometry`);
      compareNativeParts(idleParts, parts, write.contents, `${scenario.key} ${checkpoint}`);
      const rule = support.states.find((entry) => entry.checkpoint === checkpoint);
      if (rule?.placement === lastPlacement && lastReading !== undefined)
        expectNativeBox(reading.absoluteRoot, lastReading.absoluteRoot, `${checkpoint}: no undeclared movement after placement`);
    }
    lastReading = reading;
    lastPlacement = support.states.find((entry) => entry.checkpoint === checkpoint)?.placement;
    await publish({ ...context(checkpoint), observation: "extant", reading, parts, placement, aliases: mounted.aliases ?? {}, ...(readback === undefined ? {} : { readback }) });
  };
  const bodyOf = (request: Request): unknown => request.postData() === null ? null : request.postDataJSON();
  const match = (request: Request): void => {
    expect(request.method(), "Native write match method").toBe(write.method);
    const url = new URL(request.url());
    expect(url.origin, "Native write real Dispatch origin").toBe(new URL(page.url()).origin);
    expect(`${url.pathname}${url.search}`, "Native write match logical subject/operation").toBe(write.request.path);
    expect(bodyOf(request), "Native write match changed values").toEqual(write.request.body);
  };
  const first = Promise.withResolvers<Route>();
  const refusal = Promise.withResolvers<void>();
  const retry = Promise.withResolvers<Route>();
  const releaseRetry = Promise.withResolvers<void>();
  let attempts = 0;
  let retrying = false;
  let firstInFlight = false;
  let retryInFlight = false;
  const handler = async (route: Route): Promise<void> => {
    if (["GET", "HEAD", "OPTIONS"].includes(route.request().method())) { await route.continue(); return; }
    attempts++;
    if (attempts === 1) {
      first.resolve(route);
      firstInFlight = true;
      await refusal.promise;
      firstInFlight = false;
      await route.fulfill({ status: 400, contentType: "application/json", body: JSON.stringify({ error: "foundation header write refused" }) });
    } else {
      expect(retrying && attempts === 2, "Native matching retry is the only subsequent write").toBe(true);
      retry.resolve(route);
      retryInFlight = true;
      await releaseRetry.promise;
      retryInFlight = false;
      await route.continue();
    }
  };
  const absent = async (checkpoint: "pending" | "retry", request: Request): Promise<void> => {
    match(request);
    expect(checkpoint === "pending" ? firstInFlight : retryInFlight, "Native absence requires the matching real request still held before transmission/answer").toBe(true);
    await capture(checkpoint);
    await publish({ ...context(checkpoint), observation: "absent", pendingWrite: { method: request.method(), url: request.url(), body: bodyOf(request), inFlight: true } });
    lastPlacement = "absent";
  };
  const pending = async (checkpoint: "pending" | "retry", request: Request): Promise<void> => {
    const rule = support.states.find((entry) => entry.checkpoint === checkpoint);
    if (rule?.drawn === "absent") await absent(checkpoint, request);
    else { await write.pending(); await extant(checkpoint); }
  };
  let outside: ElementHandle<SVGElement | HTMLElement> | null = null;
  let pendingOwner: ElementHandle<SVGElement | HTMLElement> | null = null;
  let namedHandoffOwner: ElementHandle<SVGElement | HTMLElement> | null = null;
  try {
    await extant("idle");
    const variants = mounted.variants ?? [];
    expect(variants.map((variant) => variant.id).sort(), "Native every declared real variant").toEqual([...(scenario.variantIds ?? [])].sort());
    for (const variant of variants) {
      await publish({ ...context("idle"), observation: "variant", variant: variant.id, reading: variant.reading, aliases: variant.aliases ?? {} });
    }
    await page.route(write.request.route, handler);
    await write.start();
    const initial = (await first.promise).request();
    match(initial);
    await pending("pending", initial);
    refusal.resolve();
    await write.failed();
    await extant("failed");
    await extant("rollback");
    const retryRule = support.states.find((entry) => entry.checkpoint === "retry");
    if (retryRule === undefined) throw new Error("Missing source-supported retry state");
    const retryNative = await write.surface("failed").root.elementHandle();
    if (retryNative === null) throw new Error("Native retry must capture the CURRENT failure card, not the disconnected idle card");
    const retryOriginal = await retryNative.evaluate((node, identity) => {
      if (!node.isConnected || node.getAttribute(identity.attribute) !== identity.expected)
        throw new Error("The CURRENT initiating retry native card lacks its original bound identity");
      return { tag: node.tagName.toLowerCase(), identity: identity.expected, connected: true as const };
    }, { attribute: write.subject.identity.attribute, expected: write.subject.identity.expected });
    const retryControl = await write.retryControl.elementHandle();
    if (retryControl === null) throw new Error("The matching retry has no current native initiating control");
    expect(await retryNative.evaluate((node, control) => node.contains(control), retryControl), "The real retry control belongs to the CURRENT initiating card").toBe(true);
    const retryTriggerOriginal = await retryControl.evaluate((node) => ({
      tag: node.tagName.toLowerCase(), id: node.id, name: node.getAttribute("aria-label"), words: (node.textContent ?? "").trim(), connected: node.isConnected,
    }));
    retrying = true;
    const action = write.retry();
    const request = (await retry.promise).request();
    match(request);
    expect(request.url(), "Native matching retry URL").toBe(initial.url());
    expect(bodyOf(request), "Native matching retry intended values").toEqual(bodyOf(initial));
    await pending("retry", request);
    const retryTrigger = { before: retryTriggerOriginal, connectedAfterPlacement: await retryControl.evaluate((node) => node.isConnected) };
    await retryControl.dispose();
    if (branch === "lost") {
      await write.focus.lost.movePending();
      await expect(write.focus.lost.movedTarget, "Native lost ownership moves focus during matching retry").toBeFocused();
      outside = await write.focus.lost.movedTarget.elementHandle();
      if (outside === null) throw new Error("Native lost ownership has no actual outside owner");
      expect(await outside.evaluate((node, root) => root?.contains(node) ?? false, await write.subject.cards.elementHandle()), "Native lost ownership leaves the subject card").toBe(false);
    } else await write.focus.owned.preparePending?.();
    const active = await page.evaluateHandle(() => {
      const node = document.activeElement;
      if (!(node instanceof HTMLElement || node instanceof SVGElement)) throw new Error("No native pre-response focus owner");
      return node;
    });
    pendingOwner = active.asElement();
    if (pendingOwner === null) throw new Error("No captured native pre-response owner");
    if (branch === "owned") await write.focus.owned.validateNativeOwner?.(pendingOwner);
    const target = write.focus[branch].target;
    const handoff = branch === "owned" && write.focus.owned.handoff === "on-success";
    if (handoff) {
      if (target === undefined || support.focus?.owned === undefined)
        throw new Error("A named success handoff requires its exact independently anchored base outcome and pre-bound target");
      namedHandoffOwner = await target.elementHandle();
      if (namedHandoffOwner === null) throw new Error("The source-defined success handoff target is absent before the write answers");
    } else if (target !== undefined) await expect(target, `Native ${branch} pre-response focus comparison`).toBeFocused();
    const expectedFocusTarget = await (namedHandoffOwner ?? pendingOwner).evaluate((node) => ({
      tag: node.tagName.toLowerCase(), id: node.getAttribute("id"), role: node.getAttribute("role"),
      name: node.getAttribute("aria-label"), href: node.getAttribute("href"),
    }));
    const answered = page.waitForResponse((response) => response.request() === request);
    releaseRetry.resolve();
    const response = await answered;
    const receivedAt = performance.now();
    expect(response.ok(), `Native retry real success (${response.status()})`).toBe(true);
    await action;
    const reads: { readonly method: "GET"; readonly url: string; readonly status: number; readonly startedAt: number; readonly finishedAt: number }[] = [];
    const bodies: unknown[] = [];
    expect(write.readback.paths.length, "Native fresh domain reads are mandatory").toBeGreaterThan(0);
    for (const path of write.readback.paths) {
      const startedAt = performance.now();
      const result = await page.request.get(path, { headers: { "Cache-Control": "no-cache" } });
      expect(result.ok(), "Native fresh authoritative GET succeeds").toBe(true);
      bodies.push(await result.json());
      reads.push({ method: "GET", url: result.url(), status: result.status(), startedAt, finishedAt: performance.now() });
      expect(startedAt, "Native fresh read starts after matching real success").toBeGreaterThanOrEqual(receivedAt);
    }
    const writeResponse: unknown = await response.json();
    const domain = freezeCompletionEvidence({ reads, retryTrigger, result: write.readback.verify(bodies, writeResponse) });
    expect(domain.result.actual, "Native independent saved-destination readback").toEqual(domain.result.expected);
    await write.done();
    const compareFocus = async (): Promise<void> => {
      expect(await (namedHandoffOwner ?? pendingOwner)?.evaluate((node) => node.isConnected && node === document.activeElement), `Native ${branch}: exact source-defined focus outcome`).toBe(true);
      if (target !== undefined) await expect(target, `Native ${branch} focus comparison`).toBeFocused();
      if (branch === "lost") expect(await pendingOwner?.evaluate((node, before) => node === before, outside), "Native no focus theft keeps the identical outside owner").toBe(true);
    };
    await compareFocus();
    await page.evaluate(() => {
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      return frames.promise;
    });
    await compareFocus();
    const actualFocus = await (namedHandoffOwner ?? pendingOwner).evaluate((node) => ({
      tag: node.tagName.toLowerCase(), id: node.getAttribute("id"), role: node.getAttribute("role"),
      name: node.getAttribute("aria-label"), href: node.getAttribute("href"), text: (node.textContent ?? "").trim(),
    }));
    const final = support.states.find((entry) => entry.checkpoint === "done");
    if (final?.drawn === "removed") {
      await capture("done");
      expect(await retryNative.evaluate((node) => node.isConnected), "Removed receipt CURRENT retry native disconnects").toBe(false);
      await expect(write.subject.cards, "Removed receipt full-surface absence rejects replacements").toHaveCount(0);
      const expectedFocus = support.focus?.[branch].outcome;
      const server = reads[0];
      if (expectedFocus === undefined || server === undefined)
        throw new Error("Removed receipt has unresolved actual-base focus or fresh readback support");
      if (branch === "owned" && write.focus.owned.validateNativeOwner === undefined)
        throw new Error("Closed-list removed receipt requires its independently source-supported pre-response native-owner validation");
      const original = retryOriginal;
      await publish({
        ...context("done"), observation: "removed", readback: domain,
        receipt: {
          caller: scenario.key, subject: binding.subject, surface: binding.surface, branch, width, state: "done",
          write: { method: request.method(), url: response.url(), status: response.status(), body: bodyOf(request), receivedAt },
          readback: { expected: domain.result.expected, actual: domain.result.actual, afterSuccess: true, server },
          removal: { original, disconnected: true, subjectCardsRemaining: 0 },
          focus: { expected: expectedFocus, expectedTarget: expectedFocusTarget, actual: actualFocus, matchesTarget: true,
            movedWhilePending: branch === "lost", sameNativeOwner: true, movedOwnerDisconnected: false },
        },
      });
    } else {
      await extant("done", { ...domain, focus: { expected: expectedFocusTarget, actual: actualFocus, sameNativeOwner: true, branch } });
    }
    await retryNative.dispose();
    await mounted.exercise?.();
  } finally {
    refusal.resolve();
    releaseRetry.resolve();
    await page.unroute(write.request.route, handler);
    await Promise.all([...nodes.values()].map((node) => node.dispose()));
    await outside?.dispose();
    await pendingOwner?.dispose();
    await namedHandoffOwner?.dispose();
    await surface.dispose();
  }
}
