/**
 * Each foundation-state-<slice> exports `scenarios: readonly HeaderScenario[]`. A mount seeds
 * an empty database, supplied by the real-stack row fixture, and opens its real page at width.
 * `fields` gives each independently ordered value a stable id and its destination sheet place;
 * legacy locators belong in `base`, not in the head surface. `aliases` replaces generated ids
 * and timestamps only. A renamed caller names its original census keys in `baseKeys`, with
 * separate `baseSurfaces` where the old callers draw different headers. A write holds its first
 * matching request, fails it, then retries against Dispatch. Rewrite observes the three named
 * wording states through the real model harness before the ordinary write runs.
 */
import { type APIResponse, type ElementHandle, expect, type Locator, type Page, type Request, type Route } from "@playwright/test";
import {
  completionRecord,
  type CompletionBranch,
  type CompletionDeclaration,
  type CompletionRecord,
  freezeCompletionEvidence,
  retryTransportRecord,
  type RetryTransportEvidence,
  validateCompletionRecord,
} from "./foundation-completion";
import { driveNativeScenario, type NativeCase, type NativeExecution, type NativeWrite } from "./foundation-native";
import { settledValue } from "./settled";

export const HEADER_WIDTHS = [1440, 1024, 390] as const;
export type HeaderPlace = "issue" | "urgency" | "kind" | "who" | "time" | "status" | "actions";
export type HeaderState =
  | "idle"
  | "pending"
  | "failed"
  | "done"
  | "rewriting"
  | "rewritten"
  | "rewrite-failed";

export type HeaderField = {
  readonly id: string;
  readonly locator: Locator;
  readonly text?: "own" | "value" | {
    readonly ownRange: { readonly raw: string; readonly start: number; readonly end: number };
  };
} & (
  | { readonly place: HeaderPlace; readonly expected?: string | RegExp }
  | { readonly place: "content"; readonly expected: string | RegExp }
);

export type HeaderSurface = {
  readonly root: Locator;
  readonly title: Locator;
  readonly firstControl: Locator | null;
  readonly fields: readonly HeaderField[];
} & (
  | { readonly headerless: true; readonly header?: never }
  | { readonly headerless?: false; readonly header: Locator }
);

interface HeaderWriteStart {
  readonly pattern: string | RegExp;
  readonly method: string;
  readonly start: () => Promise<void>;
  readonly pending: () => Promise<void>;
  readonly failed: () => Promise<void>;
  readonly retry: () => Promise<void>;
}

export type HeaderWrite = HeaderWriteStart &
  (
    | {
        readonly completion: "mounted";
        readonly done: () => Promise<void>;
      }
    | {
        readonly completion: "removed";
        readonly subject: {
          readonly id: string;
          readonly surface: { readonly id: string; readonly root: Locator };
          readonly cards: Locator;
          readonly identity: { readonly locator: Locator; readonly attribute: string; readonly expected: string };
        };
        readonly request: { readonly path: string; readonly route: RegExp; readonly body: unknown };
        readonly readback: { readonly path: string; readonly select: (body: unknown) => unknown; readonly expected: unknown };
        readonly retryGate?: { readonly lost: "real-response" };
        readonly focus: {
          readonly owned: { readonly target: Locator; readonly preparePending?: () => Promise<void> };
          readonly lost: {
            readonly target: Locator;
            readonly movedTarget: Locator;
            readonly movePending: () => Promise<void>;
            readonly afterMovePending?: () => Promise<void>;
          };
        };
      }
  ) | NativeWrite;

export type MountedHeader = HeaderSurface & {
  readonly base?: HeaderSurface;
  readonly write?: HeaderWrite;
  readonly aliases?: Readonly<Record<string, string>>;
  readonly baseSurfaces?: Readonly<Record<string, HeaderSurface>>;
  readonly variants?: readonly {
    readonly id: string;
    readonly reading: HeaderReading;
    readonly aliases?: Readonly<Record<string, string>>;
  }[];
  readonly rewrite?: (
    observe: (state: "rewriting" | "rewritten" | "rewrite-failed") => Promise<void>
  ) => Promise<void>;
  readonly assertState?: (state: HeaderState) => Promise<void>;
  readonly exercise?: () => Promise<void>;
};

export interface HeaderScenario {
  readonly key: string;
  readonly baseKeys?: readonly string[];
  readonly variantIds?: readonly string[];
  readonly completion?: CompletionDeclaration;
  readonly nativeCases?: readonly NativeCase[];
  readonly mount: (page: Page, width: number, mode: "head" | "base", run?: { readonly caseId: string; readonly branch: CompletionBranch }) => Promise<MountedHeader>;
}

export interface OriginalValueField {
  readonly id: string;
  readonly locator: Locator;
  readonly expected: string | RegExp;
  readonly text?: "own";
  readonly accessibleName?: string | RegExp;
  readonly dateTime?: string | number;
  readonly role?: Parameters<Locator["getByRole"]>[0];
}

export interface OriginalValueSurface {
  readonly root: Locator;
  readonly fields: readonly OriginalValueField[];
}

export type MountedOriginalValue = OriginalValueSurface & {
  readonly aliases?: Readonly<Record<string, string>>;
  readonly exercise?: () => Promise<void>;
};

export interface OriginalValueScenario {
  readonly key: string;
  readonly contexts: readonly string[];
  readonly mount: (
    page: Page,
    width: number,
    mode: "head" | "base",
    context: string
  ) => Promise<MountedOriginalValue>;
}

export interface HeaderBox {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

export interface NativeOwnTextRangeReading {
  readonly raw: string;
  readonly start: number;
  readonly end: number;
  readonly startNode: { readonly childIndex: number; readonly offset: number };
  readonly fragments: readonly {
    readonly childIndex: number;
    readonly nodeText: string;
    readonly start: number;
    readonly end: number;
    readonly text: string;
    readonly rects: readonly HeaderBox[];
  }[];
}

export interface MeasuredHeaderField {
  readonly id: string;
  readonly place: HeaderField["place"];
  readonly words: string;
  readonly tag: string;
  readonly role: string | null;
  readonly datetime: string | null;
  readonly box: HeaderBox;
  readonly nativeOwnRange?: NativeOwnTextRangeReading;
}

export interface MeasuredRowFragment {
  readonly id: string;
  readonly part: string;
  readonly index: number;
  readonly box: HeaderBox;
}

export interface HeaderReading {
  readonly viewportWidth: number;
  readonly absoluteRoot: HeaderBox;
  readonly title: HeaderBox;
  readonly firstControl: HeaderBox | null;
  readonly headerless: boolean;
  readonly header: HeaderBox | null;
  readonly contentFrame: HeaderBox | null;
  readonly places: Readonly<Record<string, HeaderBox>>;
  readonly fields: readonly MeasuredHeaderField[];
  readonly rowFragments: readonly MeasuredRowFragment[];
}

export interface MountedHeaderExecution {
  readonly completion: "mounted";
  readonly lifecycle: "mounted" | "removed";
  readonly key: string;
  readonly width: number;
  readonly state: HeaderState;
  readonly variant?: string;
  readonly branch?: CompletionBranch;
  readonly completionRecord?: CompletionRecord;
  readonly transport?: RetryTransportEvidence;
  readonly reading: HeaderReading;
  readonly aliases: Readonly<Record<string, string>>;
}

type CompletionFocusIdentity = {
  readonly tag: string;
  readonly id: string | null;
  readonly role: string | null;
  readonly name: string | null;
  readonly href: string | null;
};

export interface RemovedHeaderExecution {
  readonly completion: "removed";
  readonly key: string;
  readonly width: number;
  readonly state: "done";
  readonly branch: CompletionBranch;
  readonly completionRecord: CompletionRecord;
  readonly transport?: RetryTransportEvidence;
  readonly retryServerResponse?: { readonly url: string; readonly status: number; readonly fetchedAt: number };
  readonly receipt: {
    readonly caller: string;
    readonly subject: string;
    readonly surface: string;
    readonly branch: CompletionBranch;
    readonly width: number;
    readonly state: "done";
    readonly write: { readonly method: string; readonly url: string; readonly status: number; readonly body: unknown; readonly receivedAt: number };
    readonly readback: {
      readonly expected: unknown;
      readonly actual: unknown;
      readonly afterSuccess: true;
      readonly server: { readonly method: "GET"; readonly url: string; readonly status: number; readonly startedAt: number; readonly finishedAt: number };
    };
    readonly removal: {
      readonly original: { readonly tag: string; readonly identity: string; readonly connected: true };
      readonly disconnected: true;
      readonly subjectCardsRemaining: 0;
    };
    readonly focus: {
      readonly expected: string;
      readonly expectedTarget: CompletionFocusIdentity;
      readonly actual: CompletionFocusIdentity & { readonly text: string };
      readonly matchesTarget: true;
      readonly movedWhilePending: boolean;
      readonly sameNativeOwner: boolean;
      readonly movedOwnerDisconnected: boolean;
    };
  };
}

export type HeaderExecution = MountedHeaderExecution | RemovedHeaderExecution | NativeExecution;

const removedExecutions = new WeakMap<RemovedHeaderExecution, RemovedHeaderExecution>();

function validateRemovedConsistency(execution: RemovedHeaderExecution, issued: RemovedHeaderExecution): void {
  validateCompletionRecord(execution.completionRecord);
  expect(execution.key, "Removed receipt consistency: caller").toBe(issued.key);
  expect(execution.receipt.caller, "Removed receipt consistency: receipt caller").toBe(issued.receipt.caller);
  expect(execution.receipt.subject, "Removed receipt consistency: subject").toBe(issued.receipt.subject);
  expect(execution.receipt.write.method, "Removed receipt consistency: write method").toBe(issued.receipt.write.method);
  expect(execution.receipt.write.url, "Removed receipt consistency: write URL").toBe(issued.receipt.write.url);
  expect(execution.receipt.write.status, "Removed receipt consistency: real success status").toBe(issued.receipt.write.status);
  expect(execution.receipt.write.status, "Removed receipt real success").toBeGreaterThanOrEqual(200);
  expect(execution.receipt.write.status, "Removed receipt real success").toBeLessThan(300);
  expect(execution.completionRecord.caller, "Removed receipt consistency: anchored caller").toBe(execution.key);
  expect(execution.completionRecord.declared.mode, "Removed receipt mode comparison").toBe("removed");
  expect(execution.state, "Removed receipt terminal state").toBe("done");
  expect(execution.receipt.readback.actual, "Removed receipt domain readback").toEqual(execution.receipt.readback.expected);
  expect(execution.receipt.readback.server.startedAt, "Removed receipt fresh read chronology").toBeGreaterThanOrEqual(execution.receipt.write.receivedAt);
  expect(execution.receipt.focus.actual, "Removed receipt expected/actual native focus comparison").toMatchObject(execution.receipt.focus.expectedTarget);
  expect(execution.receipt.focus.expected, "Removed receipt anchored focus outcome").toBe(execution.completionRecord.focus?.[execution.branch].outcome);
  expect(execution.transport, "Removed receipt records its declared source-bound retry transport").toBeDefined();
  expect(execution.transport, "Removed receipt retry transport consistency").toEqual(issued.transport);
  expect("reading" in execution, "Removed receipt contains no header geometry").toBe(false);
  expect(execution, "Removed receipt consistency: unchanged driver observations").toEqual(issued);
}

export function assertDriverRemovedExecution(execution: RemovedHeaderExecution): void {
  const issued = removedExecutions.get(execution);
  if (issued === undefined) throw new Error("Removed receipt was not issued by the shared driver");
  validateRemovedConsistency(execution, issued);
}

export function validateUnpublishedRemovedCopy(copy: RemovedHeaderExecution, original: RemovedHeaderExecution): void {
  const issued = removedExecutions.get(original);
  if (issued === undefined) throw new Error("Unpublished receipt validation requires an actual driver-issued observation");
  validateRemovedConsistency(copy, issued);
}

export interface MeasuredOriginalValueField {
  readonly id: string;
  readonly words: string;
  readonly tag: string;
  readonly role: string | null;
  readonly ariaLabel: string | null;
  readonly datetime: string | null;
  readonly box: HeaderBox;
}

export interface OriginalValueReading {
  readonly classification: "original-value";
  readonly sourceKey: string;
  readonly context: string;
  readonly width: number;
  readonly root: HeaderBox;
  readonly rootTag: string;
  readonly fields: readonly MeasuredOriginalValueField[];
}

export interface OriginalValueExecution {
  readonly classification: "original-value";
  readonly key: string;
  readonly context: string;
  readonly width: number;
  readonly reading: OriginalValueReading;
  readonly aliases: Readonly<Record<string, string>>;
}

const originalValueReadings = new WeakMap<OriginalValueReading, string>();

export function assertOriginalValueReading(reading: OriginalValueReading): void {
  const issued = originalValueReadings.get(reading);
  if (issued === undefined)
    throw new Error("Original-value reading was not issued by the native reader");
  expect(JSON.stringify(reading), "Original-value reading is unchanged after measurement").toBe(
    issued
  );
}

async function boxOf(locator: Locator, label: string, emptyPlace = false): Promise<HeaderBox> {
  await expect(locator, `${label}: exactly one seeded part`).toHaveCount(1);
  if (!emptyPlace) await expect(locator, `${label}: seeded part is visible`).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${label}: missing bounding box`);
  return box;
}

function relativeTo(box: HeaderBox, root: HeaderBox): HeaderBox {
  return { ...box, x: box.x - root.x, y: box.y - root.y };
}

async function containsElement(scope: Locator, field: Locator): Promise<boolean> {
  const element = await field.elementHandle();
  try {
    return await scope.evaluate(
      (root, element) => element !== null && root.contains(element),
      element
    );
  } finally {
    await element?.dispose();
  }
}

const ROW_HEADER_PLACES: Readonly<Record<string, readonly HeaderField["place"][]>> = {
  fold: ["actions"],
  mark: ["issue", "kind"],
  words: ["issue"],
  status: ["status"],
  attribution: ["kind", "who", "time"],
  actions: ["actions"],
  context: ["content"],
  body: ["content"],
};

async function readRowFragments(header: Locator, label: string): Promise<MeasuredRowFragment[]> {
  return header.evaluate((header, label) => {
    const limits: Record<string, number> = {
      fold: 1,
      mark: 1,
      words: 1,
      status: 2,
      attribution: 1,
      context: 1,
      actions: 3,
    };
    const nodes = [...header.querySelectorAll<HTMLElement>("[data-row-fragment]")];
    if (nodes.length === 0) return [];
    const owner = nodes[0]?.parentElement;
    if (
      !(owner instanceof HTMLElement) ||
      !owner.matches(".design-row[data-row-composition='fragments']")
    ) {
      throw new Error(`${label}: row fragments have no common layout owner`);
    }
    if (getComputedStyle(owner).display !== "grid") {
      throw new Error(`${label}: row fragment owner is not a grid`);
    }
    const style = getComputedStyle(owner);
    const columns = [...style.gridTemplateColumns.matchAll(/([\d.]+)px/gu)].map((match) =>
      Number(match[1])
    );
    const rows = [...style.gridTemplateRows.matchAll(/([\d.]+)px/gu)].map((match) =>
      Number(match[1])
    );
    const actions = Number(style.getPropertyValue("--row-action-count").trim());
    const statuses = Number(style.getPropertyValue("--row-status-count").trim());
    if (
      !Number.isInteger(actions) ||
      actions < 1 ||
      actions > 3 ||
      !Number.isInteger(statuses) ||
      statuses < 1 ||
      statuses > 2
    ) {
      throw new Error(`${label}: invalid framework-owned fragment track counts`);
    }
    const narrow = columns.length === actions + 2;
    if (!narrow && columns.length !== actions + 5) {
      throw new Error(`${label}: unexpected row fragment columns ${style.gridTemplateColumns}`);
    }
    if (rows.length !== (narrow ? statuses + 4 : statuses + 1)) {
      throw new Error(`${label}: unexpected row fragment rows ${style.gridTemplateRows}`);
    }
    const ownerBox = owner.getBoundingClientRect();
    const columnGap = Number.parseFloat(style.columnGap);
    const rowGap = Number.parseFloat(style.rowGap);
    const originX =
      ownerBox.x + Number.parseFloat(style.borderLeftWidth) + Number.parseFloat(style.paddingLeft);
    const originY =
      ownerBox.y + Number.parseFloat(style.borderTopWidth) + Number.parseFloat(style.paddingTop);
    const trackBox = (column: number, endColumn: number, row: number, endRow: number) => ({
      x:
        originX +
        columns.slice(0, column).reduce((sum, width) => sum + width, 0) +
        columnGap * column,
      y: originY + rows.slice(0, row).reduce((sum, height) => sum + height, 0) + rowGap * row,
      width:
        columns.slice(column, endColumn).reduce((sum, width) => sum + width, 0) +
        columnGap * (endColumn - column - 1),
      height:
        rows.slice(row, endRow).reduce((sum, height) => sum + height, 0) +
        rowGap * (endRow - row - 1),
    });
    const contains = (outer: HeaderBox, inner: HeaderBox) =>
      inner.x >= outer.x - 1 &&
      inner.y >= outer.y - 1 &&
      inner.x + inner.width <= outer.x + outer.width + 1 &&
      inner.y + inner.height <= outer.y + outer.height + 1;
    const overlaps = (left: HeaderBox, right: HeaderBox) =>
      Math.min(left.x + left.width, right.x + right.width) - Math.max(left.x, right.x) > 1 &&
      Math.min(left.y + left.height, right.y + right.height) - Math.max(left.y, right.y) > 1;
    const ids = new Set<string>();
    const counts: Record<string, number> = {};
    const fragments = nodes.map((node) => {
      const id = node.dataset.rowFragment ?? "";
      const part = node.dataset.rowPart ?? "";
      const index = Number(node.dataset.rowFragmentIndex);
      if (
        node.parentElement !== owner ||
        !node.classList.contains(`design-row-${part}`) ||
        !(part in limits) ||
        id === "" ||
        ids.has(id)
      ) {
        throw new Error(`${label}: invalid row fragment identity/ownership ${id}/${part}`);
      }
      ids.add(id);
      const expectedIndex = counts[part] ?? 0;
      counts[part] = expectedIndex + 1;
      if (index !== expectedIndex || counts[part] > (limits[part] ?? 0)) {
        throw new Error(`${label}: invalid ${part} fragment index ${id}/${index}`);
      }
      let column = part === "fold" ? 0 : part === "mark" ? 1 : 2;
      let endColumn = column + 1;
      let row = 0;
      let endRow = narrow ? 1 : statuses;
      if (part === "actions") {
        column = (narrow ? 2 : 5) + index;
        endColumn = column + 1;
        if (narrow) {
          row = statuses + 2;
          endRow = row + 1;
        }
      } else if (part === "status") {
        column = narrow ? 2 : 3;
        endColumn = narrow ? columns.length : column + 1;
        row = (narrow ? 1 : 0) + index;
        endRow = row + 1;
      } else if (part === "attribution") {
        column = narrow ? 2 : 4;
        endColumn = narrow ? columns.length : column + 1;
        if (narrow) {
          row = statuses + 1;
          endRow = row + 1;
        }
      } else if (part === "context") {
        endColumn = columns.length;
        row = narrow ? statuses + 3 : statuses;
        endRow = row + 1;
      } else if (narrow && part === "words") {
        endColumn = columns.length;
      }
      const rect = node.getBoundingClientRect();
      const box = { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
      if (!contains(ownerBox, box)) {
        throw new Error(`${label}: ${id} fragment is outside its shared row owner`);
      }
      if (
        box.width <= 0 ||
        box.height <= 0 ||
        !contains(trackBox(column, endColumn, row, endRow), box)
      ) {
        throw new Error(`${label}: ${id} fragment is outside its ${part} subtrack`);
      }
      return { id, part, index, box };
    });
    if (
      actions !== Math.max(1, counts.actions ?? 0) ||
      statuses !== Math.max(1, counts.status ?? 0)
    ) {
      throw new Error(`${label}: fragment counts differ from their common grid's allocated tracks`);
    }
    for (let left = 0; left < fragments.length; left++) {
      for (let right = left + 1; right < fragments.length; right++) {
        const a = fragments[left];
        const b = fragments[right];
        if (a !== undefined && b !== undefined && overlaps(a.box, b.box)) {
          throw new Error(`${label}: overlapping row fragments ${a.id}/${b.id}`);
        }
      }
    }
    for (const part of Object.keys(counts)) {
      const group = fragments.filter((fragment) => fragment.part === part);
      const x = Math.min(...group.map(({ box }) => box.x));
      const y = Math.min(...group.map(({ box }) => box.y));
      const union = {
        x,
        y,
        width: Math.max(...group.map(({ box }) => box.x + box.width)) - x,
        height: Math.max(...group.map(({ box }) => box.y + box.height)) - y,
      };
      for (const other of fragments.filter((fragment) => fragment.part !== part)) {
        if (overlaps(union, other.box)) {
          throw new Error(
            `${label}: ${part} logical region includes non-place fragment ${other.id}`
          );
        }
      }
    }
    return fragments;
  }, label);
}

export async function readHeaderSurface(
  surface: HeaderSurface,
  label: string,
  mode: "head" | "base" = "head"
): Promise<HeaderReading> {
  const root = await boxOf(surface.root, `${label} root`);
  const viewportWidth = await surface.root.evaluate(() => window.innerWidth);
  const headerless = surface.headerless === true;
  expect(surface.header === undefined, `${label}: content/header classification is explicit`).toBe(
    headerless
  );
  const header =
    surface.header === undefined
      ? null
      : relativeTo(await boxOf(surface.header, `${label} header`), root);
  const contentFrame = headerless ? { x: 0, y: 0, width: root.width, height: root.height } : null;
  const title = relativeTo(await boxOf(surface.title, `${label} title/question`), root);
  const firstControl =
    surface.firstControl === null
      ? null
      : relativeTo(await boxOf(surface.firstControl, `${label} first control`), root);
  if (surface.firstControl === null) {
    const controls =
      'a[href], button, input:not([type="hidden"]), select, textarea, summary, [role="button"], [role="checkbox"], [role="radio"], [role="switch"], [role="combobox"], [role="textbox"], [role="slider"], [role="spinbutton"], [role="tab"], [tabindex]:not([tabindex="-1"])';
    expect(
      await surface.root.evaluate((root, controls) => root.matches(controls), controls),
      `${label}: a no-control surface is not itself a control`
    ).toBe(false);
    await expect(
      surface.root.locator(controls).filter({ visible: true }),
      `${label}: explicit no-control reading has no visible control`
    ).toHaveCount(0);
  }
  const places: Record<string, HeaderBox> = {};
  const rowFragments =
    surface.header === undefined || mode === "base"
      ? []
      : await readRowFragments(surface.header, label);
  for (const part of new Set(rowFragments.map((fragment) => fragment.part))) {
    const boxes = rowFragments
      .filter((fragment) => fragment.part === part)
      .map((fragment) => fragment.box);
    const x = Math.min(...boxes.map((box) => box.x));
    const y = Math.min(...boxes.map((box) => box.y));
    places[`row:${part}`] = relativeTo(
      {
        x,
        y,
        width: Math.max(...boxes.map((box) => box.x + box.width)) - x,
        height: Math.max(...boxes.map((box) => box.y + box.height)) - y,
      },
      root
    );
  }
  if (surface.header !== undefined) {
    const placeNodes = surface.header.locator("[data-place]");
    for (const place of await placeNodes.all()) {
      const name = await place.getAttribute("data-place");
      if (name === null) throw new Error(`${label}: unnamed header place`);
      if (places[name] !== undefined) throw new Error(`${label}: duplicate header place ${name}`);
      places[name] = relativeTo(await boxOf(place, `${label} place ${name}`, true), root);
    }
    for (const part of await surface.header.locator("[data-row-part]").all()) {
      const name = await part.getAttribute("data-row-part");
      if ((await part.getAttribute("data-row-fragment")) !== null) continue;
      if (name === null || ROW_HEADER_PLACES[name] === undefined) continue;
      const key = `row:${name}`;
      if (places[key] !== undefined) throw new Error(`${label}: duplicate row header part ${name}`);
      places[key] = relativeTo(await boxOf(part, `${label} row part ${name}`, true), root);
    }
  }
  expect(surface.fields.length, `${label}: seeded fields are not empty`).toBeGreaterThan(0);
  const fields: MeasuredHeaderField[] = [];
  const nativeStarts: ({ readonly childIndex: number; readonly offset: number } | null)[] = [];
  for (const field of surface.fields) {
    expect(
      fields.some((item) => item.id === field.id),
      `${label}: duplicate field ${field.id}`
    ).toBe(false);
    const fieldLabel = `${label} field ${field.id} (${field.place})`;
    const selection = typeof field.text === "object" ? field.text.ownRange : null;
    if (selection !== null && mode !== "base")
      throw new Error(`${fieldLabel}: native own-text ranges are base-only; head fields must retain their complete words and order`);
    if (field.text !== undefined) {
      await expect(field.locator, `${fieldLabel}: text carrier exists`).toHaveCount(1);
      await expect(field.locator, `${fieldLabel}: text carrier is visible`).toBeVisible();
    }
    const content = await field.locator.evaluate(
      (element, { own, value, selection, label: fieldLabel }) => {
        let words =
          element instanceof HTMLElement ? element.innerText : (element.textContent ?? "");
        let rangeBox: HeaderBox | null = null;
        let nativeStart: { childIndex: number; offset: number } | null = null;
        let nativeOwnRange: NativeOwnTextRangeReading | null = null;
        if (selection !== null) {
          const nodes = [...element.childNodes].filter((node): node is Text => node.nodeType === Node.TEXT_NODE);
          const raw = nodes.map((node) => node.data).join("");
          if (raw !== selection.raw)
            throw new Error(`${fieldLabel}: actual raw direct text differs from the independently bound base string`);
          if (!Number.isInteger(selection.start) || !Number.isInteger(selection.end) ||
            selection.start < 0 || selection.end <= selection.start || selection.end > raw.length)
            throw new Error(`${fieldLabel}: invalid nonempty half-open UTF-16 base range`);
          const rects: DOMRect[] = [];
          const fragments: NativeOwnTextRangeReading["fragments"][number][] = [];
          let offset = 0;
          for (const node of nodes) {
            const start = Math.max(0, selection.start - offset);
            const end = Math.min(node.length, selection.end - offset);
            if (end > start) {
              if (nativeStart === null)
                nativeStart = { childIndex: [...element.childNodes].indexOf(node), offset: start };
              const range = document.createRange();
              range.setStart(node, start);
              range.setEnd(node, end);
              const drawn = [...range.getClientRects()];
              if (drawn.length === 0 || drawn.some((rect) =>
                ![rect.x, rect.y, rect.width, rect.height].every(Number.isFinite) || rect.width <= 0 || rect.height <= 0))
                throw new Error(`${fieldLabel}: selected native direct text has no positive finite rendered Range`);
              rects.push(...drawn);
              fragments.push({
                childIndex: [...element.childNodes].indexOf(node), nodeText: node.data,
                start, end, text: node.data.slice(start, end),
                rects: drawn.map((rect) => ({ x: rect.x, y: rect.y, width: rect.width, height: rect.height })),
              });
            }
            offset += node.length;
          }
          if (nativeStart === null || rects.length === 0)
            throw new Error(`${fieldLabel}: base range has no actual native direct Text nodes`);
          nativeOwnRange = { raw, start: selection.start, end: selection.end, startNode: nativeStart, fragments };
          words = raw.slice(selection.start, selection.end);
          const x = Math.min(...rects.map((rect) => rect.left));
          const y = Math.min(...rects.map((rect) => rect.top));
          rangeBox = { x, y, width: Math.max(...rects.map((rect) => rect.right)) - x, height: Math.max(...rects.map((rect) => rect.bottom)) - y };
        }
        if (value) {
          if (!(element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement)) {
            throw new Error(`${fieldLabel}: value text requires a native text field`);
          }
          words = element.value;
        }
        if (own) {
          const nodes = [...element.childNodes].filter(
            (node): node is Text => node.nodeType === Node.TEXT_NODE
          );
          const drawn = nodes.filter((node) => (node.textContent ?? "").trim() !== "");
          const rects = drawn.flatMap((node) => {
            const range = document.createRange();
            range.selectNodeContents(node);
            return [...range.getClientRects()].filter((rect) => rect.width > 0 && rect.height > 0);
          });
          if (drawn.length === 0 || rects.length === 0) {
            throw new Error(`${fieldLabel}: direct text has no rendered range`);
          }
          words = nodes.map((node) => node.textContent ?? "").join("");
          const x = Math.min(...rects.map((rect) => rect.left));
          const y = Math.min(...rects.map((rect) => rect.top));
          rangeBox = {
            x,
            y,
            width: Math.max(...rects.map((rect) => rect.right)) - x,
            height: Math.max(...rects.map((rect) => rect.bottom)) - y,
          };
        }
        const place = element.closest("[data-place]");
        const rowPart = element.closest("[data-row-part]");
        return {
          words: words.replace(/\s+/gu, " ").trim(),
          tag: own || selection !== null ? "#text" : element.tagName.toLowerCase(),
          role: own || selection !== null ? null : element.getAttribute("role"),
          datetime: own || selection !== null ? null : element.getAttribute("datetime"),
          rangeBox,
          nativeStart,
          nativeOwnRange,
          drawnPlace: place?.getAttribute("data-place") ?? null,
          placeOwned: place !== null && place.closest(".design-card-header") !== null,
          drawnRowPart: rowPart?.getAttribute("data-row-part") ?? null,
          rowPartOwned: rowPart?.parentElement?.classList.contains("design-row") === true,
          rowFragment: rowPart?.getAttribute("data-row-fragment") ?? null,
        };
      },
      { own: field.text === "own", value: field.text === "value", selection, label: fieldLabel }
    );
    nativeStarts.push(content.nativeStart);
    const box = relativeTo(content.rangeBox ?? (await boxOf(field.locator, fieldLabel)), root);
    if (content.rowFragment !== null && mode === "head") {
      const fragment = rowFragments.find((fragment) => fragment.id === content.rowFragment);
      expect(fragment, `${fieldLabel}: fragment belongs to this measured header`).toBeDefined();
      if (fragment === undefined) throw new Error(`${fieldLabel}: missing fragment owner`);
      const owner = relativeTo(fragment.box, root);
      expect(
        box.x,
        `${fieldLabel}: field stays inside its fragment's left edge`
      ).toBeGreaterThanOrEqual(owner.x - 1);
      expect(
        box.y,
        `${fieldLabel}: field stays inside its fragment's top edge`
      ).toBeGreaterThanOrEqual(owner.y - 1);
      expect(
        box.x + box.width,
        `${fieldLabel}: field stays inside its fragment's right edge`
      ).toBeLessThanOrEqual(owner.x + owner.width + 1);
      expect(
        box.y + box.height,
        `${fieldLabel}: field stays inside its fragment's bottom edge`
      ).toBeLessThanOrEqual(owner.y + owner.height + 1);
    }
    if (field.place === "content") {
      if (field.expected === undefined) {
        throw new Error(`${fieldLabel}: content field has no independently seeded expected facts`);
      }
      expect(
        await containsElement(surface.root, field.locator),
        `${fieldLabel}: content belongs to this actual card or cell`
      ).toBe(true);
    }
    if (headerless) {
      expect(field.place, `${fieldLabel}: a content field claims no header place`).toBe("content");
      if (field.expected === undefined) {
        throw new Error(`${fieldLabel}: content field has no independently seeded expected facts`);
      }
    } else if (field.place === "content") {
      if (
        mode === "head" &&
        surface.header !== undefined &&
        (await containsElement(surface.header, field.locator))
      ) {
        expect(content.drawnPlace, `${fieldLabel}: content claims no card-header place`).toBeNull();
        expect(content.rowPartOwned, `${fieldLabel}: in-grid content has a real row owner`).toBe(
          true
        );
        expect(
          ROW_HEADER_PLACES[content.drawnRowPart ?? ""] ?? [],
          `${fieldLabel}: in-grid content occupies body or context`
        ).toContain("content");
      }
    } else if (mode === "head" && content.drawnPlace === null) {
      expect(content.rowPartOwned, `${fieldLabel}: part owns an actual row grid area`).toBe(true);
      expect(
        ROW_HEADER_PLACES[content.drawnRowPart ?? ""] ?? [],
        `${label}: field ${field.id} occupies a named row ${field.place} part`
      ).toContain(field.place);
    } else if (content.drawnPlace !== null) {
      if (mode === "head") {
        expect(content.placeOwned, `${fieldLabel}: place belongs to the card-header grid`).toBe(
          true
        );
      }
      expect(content.drawnPlace, `${label}: field ${field.id} occupies ${field.place}`).toBe(
        field.place
      );
    }
    if (typeof field.expected === "string") {
      expect(content.words, `${fieldLabel}: seeded facts remain drawn`).toBe(
        field.expected.replace(/\s+/gu, " ").trim()
      );
    } else if (field.expected !== undefined) {
      expect(content.words, `${fieldLabel}: seeded facts remain drawn`).toMatch(field.expected);
    }
    fields.push({
      id: field.id,
      place: field.place,
      words: content.words,
      tag: content.tag,
      role: content.role,
      datetime: content.datetime,
      box,
      ...(content.nativeOwnRange === null ? {} : { nativeOwnRange: content.nativeOwnRange }),
    });
  }
  const nodes = await Promise.all(
    surface.fields.map((field, index) =>
      typeof field.text === "object"
        ? field.locator.evaluateHandle((element, start) => {
            if (start === null) throw new Error("A measured base range lost its native start");
            return element.childNodes[start.childIndex] ?? null;
          }, nativeStarts[index] ?? null)
        : field.text === "own"
        ? field.locator.evaluateHandle(
            (element) =>
              [...element.childNodes].find(
                (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
              ) ?? null
          )
        : field.locator.elementHandle()
    )
  );
  try {
    const order = await surface.root.evaluate(
      (_root, { elements, starts }) =>
        elements
          .map((element, index) => ({ element, index, offset: starts[index]?.offset ?? 0 }))
          .sort((left, right) => {
            if (left.element === null || right.element === null)
              throw new Error("A measured header field was unmounted");
            if (left.element === right.element) return left.offset - right.offset;
            const position = left.element.compareDocumentPosition(right.element);
            if ((position & Node.DOCUMENT_POSITION_DISCONNECTED) !== 0)
              throw new Error("Header fields are disconnected");
            return (position & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 ? -1 : 1;
          })
          .map(({ index }) => index),
      { elements: nodes, starts: nativeStarts }
    );
    return {
      viewportWidth,
      absoluteRoot: root,
      headerless,
      contentFrame,
      header,
      title,
      firstControl,
      places,
      fields: order.map((index) => fields[index]) as MeasuredHeaderField[],
      rowFragments: rowFragments.map((fragment) => ({
        ...fragment,
        box: relativeTo(fragment.box, root),
      })),
    };
  } finally {
    await Promise.all(nodes.map((node) => node?.dispose()));
  }
}

export async function readOriginalValueSurface(
  surface: OriginalValueSurface,
  sourceKey: string,
  context: string,
  width: number
): Promise<OriginalValueReading> {
  const label = `${sourceKey} original-value ${context} ${width}px`;
  expect(surface.root.page().viewportSize()?.width, `${label}: actual viewport width`).toBe(width);
  const root = await boxOf(surface.root, `${label} root`);
  expect(root.width, `${label}: positive root width`).toBeGreaterThan(0);
  expect(root.height, `${label}: positive root height`).toBeGreaterThan(0);
  expect(surface.fields.length, `${label}: seeded fields are not empty`).toBeGreaterThan(0);
  const ids = surface.fields.map((field) => field.id);
  expect(new Set(ids).size, `${label}: distinct field identities`).toBe(ids.length);
  const fields: MeasuredOriginalValueField[] = [];
  const nodes = [];
  try {
    for (const field of surface.fields) {
      const fieldLabel = `${label} field ${field.id}`;
      expect(field.id.trim(), `${fieldLabel}: nonempty identity`).not.toBe("");
      await expect(field.locator, `${fieldLabel}: one native field`).toHaveCount(1);
      await expect(field.locator, `${fieldLabel}: field is visible`).toBeVisible();
      expect(
        await containsElement(surface.root, field.locator),
        `${fieldLabel}: native containment`
      ).toBe(true);
      if (field.accessibleName !== undefined) {
        await expect(field.locator, `${fieldLabel}: native accessible name`).toHaveAccessibleName(
          field.accessibleName
        );
      }
      if (field.role !== undefined) {
        await expect(field.locator, `${fieldLabel}: native role`).toHaveRole(field.role);
      }
      if (field.dateTime !== undefined) {
        const at = await field.locator.getAttribute("datetime");
        expect(new Date(at ?? "").getTime(), `${fieldLabel}: independently seeded instant`).toBe(
          new Date(field.dateTime).getTime()
        );
      }
      const observed = await field.locator.evaluate((element, own) => {
        let words =
          element instanceof HTMLElement ? element.innerText : (element.textContent ?? "");
        let rangeBox: HeaderBox | null = null;
        if (own) {
          const text = [...element.childNodes].filter(
            (node): node is Text => node.nodeType === Node.TEXT_NODE
          );
          const rects = text
            .filter((node) => (node.textContent ?? "").trim() !== "")
            .flatMap((node) => {
              const range = document.createRange();
              range.selectNodeContents(node);
              return [...range.getClientRects()].filter(
                (rect) => rect.width > 0 && rect.height > 0
              );
            });
          if (rects.length === 0) throw new Error("Original value direct text has no drawn range");
          const x = Math.min(...rects.map((rect) => rect.x));
          const y = Math.min(...rects.map((rect) => rect.y));
          rangeBox = {
            x,
            y,
            width: Math.max(...rects.map((rect) => rect.right)) - x,
            height: Math.max(...rects.map((rect) => rect.bottom)) - y,
          };
          words = text.map((node) => node.textContent ?? "").join("");
        }
        return {
          words: words.replace(/\s+/gu, " ").trim(),
          tag: own ? "#text" : element.tagName.toLowerCase(),
          role: own
            ? null
            : (element.getAttribute("role") ?? (element.matches("a[href]") ? "link" : null)),
          ariaLabel: own ? null : element.getAttribute("aria-label"),
          datetime: own ? null : element.getAttribute("datetime"),
          rangeBox,
        };
      }, field.text === "own");
      if (typeof field.expected === "string") {
        expect(observed.words, `${fieldLabel}: independently seeded words`).toBe(
          field.expected.replace(/\s+/gu, " ").trim()
        );
      } else {
        expect(observed.words, `${fieldLabel}: independently seeded words`).toMatch(field.expected);
      }
      const absolute = observed.rangeBox ?? (await boxOf(field.locator, fieldLabel));
      for (const dimension of ["x", "y", "width", "height"] as const) {
        expect(Number.isFinite(absolute[dimension]), `${fieldLabel}: finite ${dimension}`).toBe(
          true
        );
      }
      expect(absolute.width, `${fieldLabel}: positive width`).toBeGreaterThan(0);
      expect(absolute.height, `${fieldLabel}: positive height`).toBeGreaterThan(0);
      const box = relativeTo(absolute, root);
      expect(box.x, `${fieldLabel}: inside root left`).toBeGreaterThanOrEqual(-1);
      expect(box.y, `${fieldLabel}: inside root top`).toBeGreaterThanOrEqual(-1);
      expect(box.x + box.width, `${fieldLabel}: inside root right`).toBeLessThanOrEqual(
        root.width + 1
      );
      expect(box.y + box.height, `${fieldLabel}: inside root bottom`).toBeLessThanOrEqual(
        root.height + 1
      );
      fields.push({
        id: field.id,
        words: observed.words,
        tag: observed.tag,
        role: observed.role,
        ariaLabel: observed.ariaLabel,
        datetime: observed.datetime,
        box,
      });
      nodes.push(
        field.text === "own"
          ? await field.locator.evaluateHandle(
              (element) =>
                [...element.childNodes].find(
                  (node) =>
                    node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
                ) ?? null
            )
          : await field.locator.elementHandle()
      );
    }
    const order = await surface.root.evaluate(
      (_root, elements) =>
        elements
          .map((element, index) => ({ element, index }))
          .sort((left, right) => {
            if (left.element === null || right.element === null)
              throw new Error("Original value field was removed");
            if (left.element === right.element)
              throw new Error("Original value fields alias one native node");
            const position = left.element.compareDocumentPosition(right.element);
            if (position & Node.DOCUMENT_POSITION_DISCONNECTED)
              throw new Error("Original value fields are disconnected");
            return position & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1;
          })
          .map(({ index }) => index),
      nodes
    );
    const reading: OriginalValueReading = {
      classification: "original-value",
      sourceKey,
      context,
      width,
      root,
      rootTag: await surface.root.evaluate((element) => element.tagName.toLowerCase()),
      fields: order.map((index) => fields[index] as MeasuredOriginalValueField),
    };
    originalValueReadings.set(reading, JSON.stringify(reading));
    return reading;
  } finally {
    await Promise.all(nodes.map((node) => node?.dispose()));
  }
}

export async function driveOriginalValueScenario(
  page: Page,
  scenario: OriginalValueScenario,
  width: number,
  context: string,
  observe: (execution: OriginalValueExecution) => Promise<void>
): Promise<void> {
  await page.setViewportSize({ width, height: 900 });
  const mounted = await scenario.mount(page, width, "head", context);
  const reading = await settledValue(`${scenario.key} ${context} original value`, () =>
    readOriginalValueSurface(mounted, scenario.key, context, width)
  );
  await observe({
    classification: "original-value",
    key: scenario.key,
    context,
    width,
    reading,
    aliases: mounted.aliases ?? {},
  });
  await mounted.exercise?.();
}

function stableBox(before: HeaderBox, after: HeaderBox, label: string, size: boolean): void {
  for (const dimension of size ? (["x", "y", "width", "height"] as const) : (["x", "y"] as const)) {
    expect(
      Math.abs(after[dimension] - before[dimension]),
      `${label}: ${dimension} moved from ${before[dimension]} to ${after[dimension]}`
    ).toBeLessThanOrEqual(1);
  }
}

export function expectStableHeader(
  before: HeaderReading,
  after: HeaderReading,
  label: string
): void {
  stableBox(before.title, after.title, `${label} title/question`, true);
  if (before.firstControl === null || after.firstControl === null) {
    expect(after.firstControl, `${label}: first-control presence is unchanged`).toBe(
      before.firstControl
    );
  } else {
    stableBox(before.firstControl, after.firstControl, `${label} first control`, true);
  }
  expect(after.headerless, `${label}: content/header ownership is unchanged`).toBe(
    before.headerless
  );
  if (before.header !== null && after.header !== null) {
    stableBox(before.header, after.header, `${label} header`, true);
  } else {
    expect(after.header, `${label}: header presence is unchanged`).toBe(before.header);
  }
  if (before.contentFrame !== null && after.contentFrame !== null) {
    stableBox(before.contentFrame, after.contentFrame, `${label} content frame`, true);
  } else {
    expect(after.contentFrame, `${label}: content-frame presence is unchanged`).toBe(
      before.contentFrame
    );
  }
  expect(Object.keys(after.places), `${label}: header places remain mounted`).toEqual(
    Object.keys(before.places)
  );
  for (const [place, box] of Object.entries(before.places)) {
    const next = after.places[place];
    if (next === undefined) throw new Error(`${label}: missing place ${place}`);
    stableBox(box, next, `${label} place ${place}`, true);
  }
  expect(
    after.rowFragments.map(({ id, part, index }) => ({ id, part, index })),
    `${label}: fragment identities and owners remain mounted`
  ).toEqual(before.rowFragments.map(({ id, part, index }) => ({ id, part, index })));
  for (const fragment of before.rowFragments) {
    const next = after.rowFragments.find((candidate) => candidate.id === fragment.id);
    if (next === undefined) throw new Error(`${label}: missing fragment ${fragment.id}`);
    stableBox(fragment.box, next.box, `${label} fragment ${fragment.id} (${fragment.part})`, true);
  }
  for (const field of before.fields) {
    if (field.place === "status" || field.place === "actions") continue;
    const next = after.fields.find((candidate) => candidate.id === field.id);
    expect(next, `${label}: missing field ${field.id} in ${field.place}`).toBeDefined();
    if (next === undefined) throw new Error(`${label}: missing field ${field.id}`);
    expect(next.words, `${label}: field ${field.id} changed words`).toBe(field.words);
    stableBox(field.box, next.box, `${label} field ${field.id} (${field.place})`, true);
  }
}

export async function driveHeaderScenario(
  page: Page,
  scenario: HeaderScenario,
  width: number,
  observe: (execution: HeaderExecution) => Promise<void>,
  branch: CompletionBranch = "owned",
  selected?: NativeCase
): Promise<void> {
  const declaration = selected?.completion ?? scenario.completion;
  const evidence = declaration === undefined ? undefined : completionRecord(scenario.key, declaration);
  await page.setViewportSize({ width, height: 900 });
  const mounted = await scenario.mount(page, width, "head", selected === undefined ? undefined : { caseId: selected.id, branch });
  const write = mounted.write;
  expect(write === undefined, `${scenario.key}: every writer declares its completion before execution`).toBe(evidence === undefined);
  if (write !== undefined) {
    expect(write.completion, `${scenario.key}: write/declaration mode comparison`).toBe(evidence?.declared.mode);
  }
  if (write?.completion === "transition") {
    if (evidence === undefined || selected === undefined)
      throw new Error(`${scenario.key}: native transition requires an explicitly applicable pre-run case`);
    await driveNativeScenario(page, scenario, mounted, write, evidence, width, selected, branch, observe);
    return;
  }
  const transport = retryTransportRecord(scenario.key,
    write?.completion === "removed" && branch === "lost" && write.retryGate?.lost === "real-response"
      ? "real-response" : "pre-transmission");
  const executionContext = {
    ...(evidence === undefined ? {} : { completionRecord: evidence }),
    ...(write?.completion === "removed" ? { branch } : {}),
    ...(write?.completion === "removed" ? { transport } : {}),
  };
  const variants = mounted.variants ?? [];
  const variantIds = variants.map((variant) => variant.id);
  expect(new Set(variantIds).size, `${scenario.key}: unique real variant identities`).toBe(variantIds.length);
  expect([...variantIds].sort(), `${scenario.key} ${width}px: every declared real variant was measured`).toEqual([...(scenario.variantIds ?? [])].sort());
  for (const variant of variants) {
    expect(variant.id.trim(), `${scenario.key}: nonempty real variant identity`).not.toBe("");
    expect(variant.reading.viewportWidth, `${scenario.key} ${variant.id}: actual variant viewport`).toBe(width);
    await observe({
      completion: "mounted", lifecycle: "mounted", key: scenario.key, width, state: "idle",
      variant: variant.id, reading: variant.reading, aliases: variant.aliases ?? {}, ...executionContext,
    });
  }
  await expect(mounted.root, `${scenario.key}: original-root validation before write`).toHaveCount(1);
  const originalRoot = await mounted.root.elementHandle();
  if (originalRoot === null) throw new Error(`${scenario.key}: original-root validation: no native node`);
  let original: RemovedHeaderExecution["receipt"]["removal"]["original"] | undefined;
  let surfaceBefore: ElementHandle<SVGElement | HTMLElement> | null = null;
  if (write?.completion === "removed") {
    expect(write.subject.id.trim(), `${scenario.key}: original subject is declared before write`).not.toBe("");
    expect(write.subject.surface.id.trim(), `${scenario.key}: original surface is declared before write`).not.toBe("");
    await expect(write.subject.surface.root, `${scenario.key}: unique original surface`).toHaveCount(1);
    surfaceBefore = await write.subject.surface.root.elementHandle();
    await expect(write.subject.cards, `${scenario.key}: original-root validation identifies exactly one subject card`).toHaveCount(1);
    expect(await write.subject.cards.evaluate((node, root) => node === root, originalRoot), `${scenario.key}: subject card is the captured original root`).toBe(true);
    expect(await containsElement(write.subject.surface.root, mounted.root), `${scenario.key}: original root belongs to the declared surface`).toBe(true);
    expect(await containsElement(mounted.root, write.subject.identity.locator), `${scenario.key}: native subject identity belongs to original root`).toBe(true);
    await expect(write.subject.identity.locator, `${scenario.key}: actual original subject`).toHaveAttribute(write.subject.identity.attribute, write.subject.identity.expected);
    const tag = await originalRoot.evaluate((node) => node.tagName.toLowerCase());
    original = { tag, identity: await write.subject.identity.locator.getAttribute(write.subject.identity.attribute) as string, connected: true };
  }
  const assertOriginalMounted = async (state: HeaderState): Promise<void> => {
    const boundary = state === "done" ? "mounted-done measurement" : "mounted-state measurement";
    expect(await originalRoot.evaluate((root) => root.isConnected), `${scenario.key} ${state} ${width}px: ${boundary} requires the original native root`).toBe(true);
    expect(await mounted.root.evaluate((root, original) => root === original, originalRoot), `${scenario.key} ${state}: ${boundary} cannot borrow a replacement root`).toBe(true);
  };
  const read = async (state: HeaderState) => {
    await assertOriginalMounted(state);
    const reading = await settledValue(`${scenario.key} ${state} ${width}px geometry`, () =>
      readHeaderSurface(mounted, `${scenario.key} ${state} ${width}px`)
    );
    expect(reading.viewportWidth, `${scenario.key} ${state}: actual browser viewport`).toBe(width);
    return reading;
  };
  await mounted.assertState?.("idle");
  let baseline = await read("idle");
  const observeState = async (state: HeaderState): Promise<void> => {
    await mounted.assertState?.(state);
    const reading = await read(state);
    expectStableHeader(baseline, reading, `${scenario.key} ${state} ${width}px`);
    await observe({
      completion: "mounted", lifecycle: write?.completion ?? "mounted", key: scenario.key,
      state, width, reading, aliases: mounted.aliases ?? {}, ...executionContext,
    });
  };
  await observe({
    completion: "mounted", lifecycle: write?.completion ?? "mounted", key: scenario.key,
    state: "idle", width, reading: baseline, aliases: mounted.aliases ?? {}, ...executionContext,
  });
  if (mounted.rewrite !== undefined) {
    await mounted.rewrite(observeState);
    baseline = await read("rewritten");
  }
  if (write === undefined) {
    await mounted.exercise?.();
    await originalRoot.dispose();
    return;
  }
  const expectedOutcome = write.completion === "removed" ? structuredClone(write.readback.expected) : undefined;
  if (write.completion === "removed") {
    expect(expectedOutcome, `${scenario.key}: independently seeded full domain readback is required`).not.toBeUndefined();
  }
  const requestBody = (request: Request): unknown => request.postData() === null ? null : request.postDataJSON();
  const assertWriteMatch = (request: Request): void => {
    expect(request.method(), `${scenario.key}: write match method`).toBe(write.method);
    if (write.completion !== "removed") return;
    const url = new URL(request.url());
    expect(url.origin, `${scenario.key}: write match real Dispatch origin`).toBe(new URL(page.url()).origin);
    expect(`${url.pathname}${url.search}`, `${scenario.key}: write match subject/URL ${write.subject.id}`).toBe(write.request.path);
    expect(requestBody(request), `${scenario.key}: write match changed values`).toEqual(write.request.body);
  };
  const held = Promise.withResolvers<Route>();
  const release = Promise.withResolvers<void>();
  const handled = Promise.withResolvers<void>();
  const retryRelease = Promise.withResolvers<void>();
  let retryRoute: Route | undefined;
  let refusedRequest: Request | undefined;
  let retryFetch: Promise<APIResponse> | undefined;
  let retryServerResponse: RemovedHeaderExecution["retryServerResponse"];
  let retrying = false;
  let first = true;
  let focusBefore: ElementHandle<SVGElement | HTMLElement> | null = null;
  let expectedFocusTarget: CompletionFocusIdentity | undefined;
  const routePattern = write.completion === "removed" ? write.request.route : write.pattern;
  const handler = async (route: Route): Promise<void> => {
    if (write.completion === "removed"
      ? ["GET", "HEAD", "OPTIONS"].includes(route.request().method())
      : route.request().method() !== write.method) {
      await route.continue();
      return;
    }
    if (!first) {
      if (retrying && retryRoute === undefined) {
        retryRoute = route;
        if (transport.mode === "real-response") {
          assertWriteMatch(route.request());
          if (refusedRequest === undefined) throw new Error(`${scenario.key}: real-response retry has no validated refused request`);
          expect(route.request().url(), `${scenario.key}: real-response retry matches the refused URL before transmission`).toBe(refusedRequest.url());
          expect(requestBody(route.request()), `${scenario.key}: real-response retry matches refused values before transmission`).toEqual(requestBody(refusedRequest));
          retryFetch = route.fetch();
          const response = await retryFetch;
          retryServerResponse = { url: response.url(), status: response.status(), fetchedAt: performance.now() };
          await retryRelease.promise;
          await route.fulfill({ response });
          return;
        }
        await retryRelease.promise;
      }
      await route.continue();
      return;
    }
    first = false;
    held.resolve(route);
    await release.promise;
    try {
      await route.fulfill({
        status: 400, contentType: "application/json",
        body: JSON.stringify({ error: "foundation header write refused" }),
      });
    } catch (error) {
      const failure = route.request().failure()?.errorText ?? "no request failure recorded";
      throw new Error(
        `${scenario.key} ${width}px: the held ${write.method} ended before its refusal (${failure})`,
        { cause: error }
      );
    } finally {
      handled.resolve();
    }
  };
  await page.route(routePattern, handler);
  try {
    await write.start();
    await expect.poll(() => first, { message: `${scenario.key}: write evidence/write match: expected pending ${write.method} ${write.pattern}` }).toBe(false);
    const heldValue = (await held.promise).request();
    assertWriteMatch(heldValue);
    refusedRequest = heldValue;
    await assertOriginalMounted("pending");
    await write.pending().catch(async (error: unknown) => {
      await assertOriginalMounted("pending");
      throw error;
    });
    await observeState("pending");
    release.resolve();
    await write.failed().catch(async (error: unknown) => {
      await assertOriginalMounted("failed");
      throw error;
    });
    await observeState("failed");
    retrying = true;
    // Some real picker callbacks wait for their popup to close; releasing the held retry must not wait on that callback.
    let retryError: unknown;
    const retryAction = write.retry().catch((error: unknown) => { retryError = error; });
    await expect.poll(() => {
      if (retryError !== undefined) throw retryError;
      return retryRoute !== undefined;
    }, { message: `${scenario.key}: write evidence/write match: matching real retry must be sent` }).toBe(true);
    if (retryRoute === undefined) throw new Error(`${scenario.key}: missing retry write evidence`);
    assertWriteMatch(retryRoute.request());
    expect(retryRoute.request().url(), `${scenario.key}: write match retry URL`).toBe(heldValue.url());
    expect(requestBody(retryRoute.request()), `${scenario.key}: write match retry changed values`).toEqual(requestBody(heldValue));
    if (transport.mode === "real-response") {
      if (retryFetch === undefined) throw new Error(`${scenario.key}: missing single real-response fetch`);
      await retryFetch;
      await assertOriginalMounted("pending");
    }
    await assertOriginalMounted("pending");
    if (write.completion === "removed") {
      await write.pending().catch(async (error: unknown) => {
        await assertOriginalMounted("pending");
        throw error;
      });
      if (branch === "lost") {
        await write.focus.lost.movePending();
        await expect(write.focus.lost.movedTarget, `${scenario.key}: lost-ownership focus move while retry is pending`).toBeFocused();
        focusBefore = await write.focus.lost.movedTarget.elementHandle();
        expect(focusBefore, `${scenario.key}: actual outside native focus owner`).not.toBeNull();
        expect(await containsElement(mounted.root, write.focus.lost.movedTarget), `${scenario.key}: lost-ownership move leaves the original card`).toBe(false);
        await write.focus.lost.afterMovePending?.();
      } else {
        await write.focus.owned.preparePending?.();
      }
      await assertOriginalMounted("pending");
      expectedFocusTarget = await write.focus[branch].target.evaluate((node) => ({
        tag: node.tagName.toLowerCase(), id: node.getAttribute("id"), role: node.getAttribute("role"),
        name: node.getAttribute("aria-label"), href: node.getAttribute("href"),
      }));
    }
    const retryRequest = retryRoute.request();
    const answered = page.waitForResponse((response) => response.request() === retryRequest);
    retryRelease.resolve();
    const response = await answered;
    const successAt = performance.now();
    expect(response.ok(), `${scenario.key}: real success: retry reached Dispatch (${response.status()})`).toBe(true);
    if (transport.mode === "real-response") {
      if (retryServerResponse === undefined) throw new Error(`${scenario.key}: missing held real server response evidence`);
      expect(response.url(), `${scenario.key}: browser observes the same held real response URL`).toBe(retryServerResponse.url);
      expect(response.status(), `${scenario.key}: browser observes the same held real response status`).toBe(retryServerResponse.status);
      expect(successAt, `${scenario.key}: fetched response is not browser-observed success`).toBeGreaterThanOrEqual(retryServerResponse.fetchedAt);
    }
    await retryAction;
    if (retryError !== undefined) throw retryError;
    if (write.completion === "removed") {
      if (evidence === undefined || original === undefined) throw new Error(`${scenario.key}: missing original-root/completion evidence`);
      let outcome: unknown;
      let server: RemovedHeaderExecution["receipt"]["readback"]["server"] | undefined;
      await expect.poll(async () => {
        const startedAt = performance.now();
        const readback = await page.request.get(write.readback.path, { headers: { "Cache-Control": "no-cache" } });
        expect(readback.ok(), `${scenario.key}: domain readback fresh GET succeeds`).toBe(true);
        const body: unknown = await readback.json();
        outcome = write.readback.select(body);
        server = { method: "GET", url: readback.url(), status: readback.status(), startedAt, finishedAt: performance.now() };
        return outcome;
      }, { message: `${scenario.key}: domain readback: exact fresh server read after real success` }).toEqual(expectedOutcome);
      if (server === undefined) throw new Error(`${scenario.key}: missing fresh server read evidence`);
      expect(server.startedAt, `${scenario.key}: fresh read starts after the matching real success`).toBeGreaterThanOrEqual(successAt);
      await expect.poll(() => originalRoot.evaluate((root) => root.isConnected), {
        message: `${scenario.key}: captured-node root removal`,
      }).toBe(false);
      expect(await surfaceBefore?.evaluate((surface) => surface.isConnected), `${scenario.key}: original surface remains available for subject absence`).toBe(true);
      expect(await write.subject.surface.root.evaluate((surface, before) => surface === before, surfaceBefore), `${scenario.key}: original surface is not replaced to evade subject absence`).toBe(true);
      await expect(write.subject.cards, `${scenario.key}: subject/surface absence rejects a replacement card for ${write.subject.id}`).toHaveCount(0);
      await expect(mounted.root, `${scenario.key}: original lookup is absent after captured-node removal`).toHaveCount(0);
      const target = write.focus[branch].target;
      const compareFocus = async (): Promise<void> => {
        await expect(target, `${scenario.key}: ${branch === "owned" ? "owned-focus" : "lost-ownership"} comparison`).toBeFocused();
        if (branch === "lost") {
          if (await focusBefore?.evaluate((node) => node.isConnected)) {
            expect(await target.evaluate((node, before) => node === before, focusBefore), `${scenario.key}: lost-ownership comparison keeps the same native owner`).toBe(true);
          } else {
            expect(await target.evaluate((node) => node === document.body), `${scenario.key}: lost-ownership comparison leaves native body focus after the outside owner is removed`).toBe(true);
          }
        }
      };
      await compareFocus();
      await page.evaluate(() => {
        const frames = Promise.withResolvers<void>();
        requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
        return frames.promise;
      });
      await compareFocus();
      const actualFocus = await target.evaluate((node) => ({
        tag: node.tagName.toLowerCase(), id: node.getAttribute("id"), role: node.getAttribute("role"),
        name: node.getAttribute("aria-label"), href: node.getAttribute("href"), text: (node.textContent ?? "").trim(),
      }));
      const expectedFocus = evidence.focus?.[branch].outcome;
      if (expectedFocus === undefined || expectedFocusTarget === undefined) throw new Error(`${scenario.key}: unresolved anchored ${branch} focus`);
      const execution: RemovedHeaderExecution = freezeCompletionEvidence({
        completion: "removed", key: scenario.key, width, state: "done", branch, completionRecord: evidence,
        transport, ...(retryServerResponse === undefined ? {} : { retryServerResponse }),
        receipt: {
          caller: scenario.key, subject: write.subject.id, surface: write.subject.surface.id, branch, width, state: "done",
          write: { method: response.request().method(), url: response.url(), status: response.status(), body: requestBody(response.request()), receivedAt: successAt },
          readback: { expected: expectedOutcome, actual: structuredClone(outcome), afterSuccess: true, server },
          removal: { original, disconnected: true, subjectCardsRemaining: 0 },
          focus: {
            expected: expectedFocus, expectedTarget: expectedFocusTarget, actual: actualFocus, matchesTarget: true, movedWhilePending: branch === "lost",
            sameNativeOwner: branch === "lost" && await target.evaluate((node, before) => node === before, focusBefore),
            movedOwnerDisconnected: branch === "lost" && await focusBefore?.evaluate((node) => !node.isConnected) === true,
          },
        },
      });
      removedExecutions.set(execution, freezeCompletionEvidence(structuredClone(execution)));
      assertDriverRemovedExecution(execution);
      await observe(execution);
    } else {
      await assertOriginalMounted("done");
      await write.done().catch(async (error: unknown) => {
        await assertOriginalMounted("done");
        throw error;
      });
      await observeState("done");
    }
    await mounted.exercise?.();
  } finally {
    release.resolve();
    retryRelease.resolve();
    if (!first) await handled.promise;
    await page.unroute(routePattern, handler);
    await originalRoot.dispose();
    await surfaceBefore?.dispose();
    await focusBefore?.dispose();
  }
}
