import { afterEach, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import type { ContributionKind } from "../web/scripts/contributions/kind";
import { kind as draftKind } from "../web/scripts/contributions/kinds/draft";
import { kind as mountKind } from "../web/scripts/contributions/kinds/mount";
import { kind as scopeKind } from "../web/scripts/contributions/kinds/scope";
import { kind as settingsKind } from "../web/scripts/contributions/kinds/settings";
import { kind as writeKind } from "../web/scripts/contributions/kinds/write";
import {
  ContributionErrors,
  loadKinds,
  printSets,
  renderIndex,
} from "../web/scripts/contributions/render";

const made: string[] = [];

afterEach(() => {
  for (const directory of made.splice(0)) rmSync(directory, { force: true, recursive: true });
});

function tree(files: Record<string, string>): string {
  const root = mkdtempSync(join(tmpdir(), "contributions-shell-"));
  made.push(root);
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), text);
  }
  return root;
}

async function errorsOf(kind: ContributionKind, root: string): Promise<readonly string[]> {
  try {
    await renderIndex({ kinds: [kind], packageDir: root });
  } catch (error) {
    if (error instanceof ContributionErrors) return error.errors;
    throw error;
  }
  throw new Error("the run passed");
}

async function moduleOf(kind: ContributionKind, root: string, module: string): Promise<string> {
  const text = (await renderIndex({ kinds: [kind], packageDir: root })).modules.get(module);
  if (text === undefined) throw new Error(`the ${kind.name} kind wrote no ${module}`);
  return text;
}

describe("the scope kind", () => {
  test("writes SCOPES in the order of `order`, and the type KeymapScope", async () => {
    const root = tree({
      "web/src/features/b/b.scope.ts":
        'import type { ScopeContribution } from "../../contributions/scope";\n' +
        'export const contribution = { id: "b-list", label: "B list", order: 20 } satisfies ScopeContribution;\n',
      "web/src/features/a/a.scope.ts":
        'export const contribution = { id: "a", label: "A", order: 10 };\n',
    });
    expect(await moduleOf(scopeKind, root, "web/src/contributions/ids.generated.ts")).toEndWith(
      "export const SCOPES = [\n" +
        '  { id: "a", label: "A" },\n' +
        '  { id: "b-list", label: "B list" },\n' +
        "] as const;\n\n" +
        'export type KeymapScope = (typeof SCOPES)[number]["id"];\n'
    );
    expect(await printSets({ kinds: [scopeKind], packageDir: root })).toEqual([
      "scope 1 a A",
      "scope 2 b-list B list",
    ]);
  });

  test("fails on an import of a value, on an order that two scopes give, and on an id that is not lowercase-dashed", async () => {
    const root = tree({
      "web/src/features/a/a.scope.ts":
        'import { LABEL } from "./label";\n' +
        'export const contribution = { id: "a", label: "A", order: 10 };\n',
      "web/src/features/c/c.scope.ts":
        'export const contribution = { id: "c", label: "C", order: 10 };\n',
    });
    expect(await errorsOf(scopeKind, root)).toEqual([
      "web/src/features/a/a.scope.ts: imports ./label: a scope file imports only types: the index reads its literals, and no code loads it",
      "two scope contributions have the order 10: web/src/features/a/a.scope.ts (contribution) and web/src/features/c/c.scope.ts (contribution)",
    ]);
    const bad = tree({
      "web/src/features/a/a.scope.ts":
        'export const contribution = { id: "Big Scope", label: "A", order: 10 };\n',
    });
    expect(await errorsOf(scopeKind, bad)).toEqual([
      'web/src/features/a/a.scope.ts: id "Big Scope" is not a lowercase-dashed name',
    ]);
  });
});

describe("the mount kind", () => {
  test("writes each place's mounts in the order of `order`, and SHELL_MOUNT_IDS", async () => {
    const root = tree({
      "web/src/features/x/x-dialog.mount.tsx":
        'export const contribution = { id: "x-dialog", order: 20, place: "overlay", Mount: XDialog };\n',
      "web/src/features/y/y.mount.tsx":
        'export const contribution = { id: "y", order: 10, place: "overlay", Mount: Y };\n',
      "web/src/features/z/z.mount.tsx":
        'export const contribution = { id: "z", order: 10, place: "signed-out", Mount: Z };\n',
    });
    const { modules } = await renderIndex({ kinds: [mountKind], packageDir: root });
    const mounts = modules.get("web/src/mounts.generated.ts") ?? "";
    expect(mounts).toContain(
      'import type { ShellMountContribution, ShellMountPlace } from "./contributions/mount";\n' +
        'import { contribution as yMount } from "./features/y/y.mount";\n' +
        'import { contribution as zMount } from "./features/z/z.mount";\n' +
        'import { contribution as xDialogMount } from "./features/x/x-dialog.mount";\n'
    );
    expect(mounts).toEndWith(
      "> = {\n" +
        '  "status-corner": [],\n' +
        '  "overlay": [yMount, xDialogMount],\n' +
        '  "signed-in": [],\n' +
        '  "signed-out": [zMount],\n' +
        "};\n"
    );
    expect(modules.get("web/src/contributions/ids.generated.ts")).toContain(
      'export const SHELL_MOUNT_IDS = [\n  "y",\n  "z",\n  "x-dialog",\n] as const;\n'
    );
  });

  test("fails on a place the shell does not draw, and on two mounts of one place with one order", async () => {
    const root = tree({
      "web/src/features/x/x.mount.tsx":
        'export const contribution = { id: "x", order: 10, place: "overlay", Mount: X };\n',
      "web/src/features/y/y.mount.tsx":
        'export const contribution = { id: "y", order: 10, place: "overlay", Mount: Y };\n',
      "web/src/features/z/z.mount.tsx":
        'export const contribution = { id: "z", order: 10, place: "drawer", Mount: Z };\n',
    });
    expect(await errorsOf(mountKind, root)).toEqual([
      "two mounts of the place overlay have the order 10: web/src/features/x/x.mount.tsx and web/src/features/y/y.mount.tsx",
      'web/src/features/z/z.mount.tsx: place "drawer" is not one of status-corner, overlay, signed-in, signed-out',
    ]);
  });
});

describe("the write-kind kind", () => {
  test("writes WRITE_KINDS by name, and gives a second export of one name an alias", async () => {
    const root = tree({
      "web/src/features/a/a-writes.ts":
        'export const pinWrite = defineWriteKind({ name: "pin", run: send });\n',
      "web/src/features/b/b-writes.ts":
        'export const pinWrite = defineWriteKind({ name: "unpin", run: send });\n',
    });
    expect(await moduleOf(writeKind, root, "web/src/writes.generated.ts")).toEndWith(
      'import type { AnyWriteKind } from "./features/writes/write-store";\n' +
        'import { pinWrite } from "./features/a/a-writes";\n' +
        'import { pinWrite as pinWrite2 } from "./features/b/b-writes";\n\n' +
        "export const WRITE_KINDS: readonly AnyWriteKind[] = [\n  pinWrite,\n  pinWrite2,\n];\n"
    );
  });

  test("fails on a name that two kinds give, and on a call outside an exported top-level const", async () => {
    const root = tree({
      "web/src/features/a/a-writes.ts":
        'export const pinWrite = defineWriteKind({ name: "pin", run: send });\n',
      "web/src/features/c/c-writes.ts":
        'export const otherPin = defineWriteKind({ name: "pin", run: send });\n' +
        'const hidden = defineWriteKind({ name: "hidden", run: send });\n',
    });
    expect(await errorsOf(writeKind, root)).toEqual([
      "web/src/features/c/c-writes.ts:2: calls defineWriteKind outside an exported top-level const",
      'two write-kind contributions have the name "pin": web/src/features/a/a-writes.ts (pinWrite) and web/src/features/c/c-writes.ts (otherPin)',
    ]);
  });
});

describe("the draft-store kind", () => {
  test("writes every store's names into DRAFT_STORE_NAMES, and the stores into DRAFT_STORES", async () => {
    const root = tree({
      "web/src/features/a/answer-drafts.ts":
        'export const answerDraftStore = defineDraftStore({ id: "answer", names: ["answer"], reset });\n',
      "web/src/features/b/unsent-drafts.ts":
        'export const unsentDraftStore = defineDraftStore({ id: "unsent", names: ["unsent", "away"], reset });\n',
    });
    const { modules } = await renderIndex({ kinds: [draftKind], packageDir: root });
    expect(modules.get("web/src/contributions/ids.generated.ts")).toEndWith(
      'export const DRAFT_STORE_NAMES = [\n  "answer",\n  "unsent",\n  "away",\n] as const;\n\n' +
        "export type DraftStoreName = (typeof DRAFT_STORE_NAMES)[number];\n"
    );
    expect(modules.get("web/src/drafts.generated.ts")).toEndWith(
      'import { answerDraftStore } from "./features/a/answer-drafts";\n' +
        'import { unsentDraftStore } from "./features/b/unsent-drafts";\n\n' +
        "export const DRAFT_STORES = [\n  answerDraftStore,\n  unsentDraftStore,\n] as const;\n"
    );
  });

  test("fails on a store name that two stores give, and on a store with no names", async () => {
    const root = tree({
      "web/src/features/b/unsent-drafts.ts":
        'export const unsentDraftStore = defineDraftStore({ id: "unsent", names: ["unsent", "away"], reset });\n',
      "web/src/features/c/away-drafts.ts":
        'export const awayDraftStore = defineDraftStore({ id: "away", names: ["away"], reset });\n',
    });
    expect(await errorsOf(draftKind, root)).toEqual([
      'two draft-store contributions have the names "away": web/src/features/b/unsent-drafts.ts (unsentDraftStore) and web/src/features/c/away-drafts.ts (awayDraftStore)',
    ]);
    const empty = tree({
      "web/src/features/c/away-drafts.ts":
        'export const awayDraftStore = defineDraftStore({ id: "away", names: [], reset });\n',
    });
    expect(await errorsOf(draftKind, empty)).toEqual([
      "web/src/features/c/away-drafts.ts: awayDraftStore: names is not a list of one or more lowercase-dashed store names",
    ]);
  });
});

describe("the settings-section kind", () => {
  test("writes SETTINGS_SECTIONS in the order of `order`, inside the Settings feature", async () => {
    const root = tree({
      "web/src/features/push/phone.settings.tsx":
        'export const contribution = { id: "phone-notifications", order: 90, Section: Phone };\n',
      "web/src/features/projects/projects.settings.tsx":
        'export const contribution = { id: "projects", order: 10, Section: Projects };\n',
    });
    expect(
      await moduleOf(settingsKind, root, "web/src/features/settings/sections.generated.ts")
    ).toEndWith(
      'import type { SettingsSectionContribution } from "../../contributions/settings";\n' +
        'import { contribution as projectsSection } from "../projects/projects.settings";\n' +
        'import { contribution as phoneNotificationsSection } from "../push/phone.settings";\n\n' +
        "export const SETTINGS_SECTIONS: readonly SettingsSectionContribution[] = [\n" +
        "  projectsSection,\n  phoneNotificationsSection,\n];\n"
    );
  });

  test("fails on an order that two sections give, and on a list of sections in one file", async () => {
    const root = tree({
      "web/src/features/a/a.settings.tsx":
        'export const contribution = { id: "a", order: 10, Section: A };\n',
      "web/src/features/b/b.settings.tsx":
        'export const contribution = { id: "b", order: 10, Section: B };\n',
    });
    expect(await errorsOf(settingsKind, root)).toEqual([
      "two settings-section contributions have the order 10: web/src/features/a/a.settings.tsx (contribution) and web/src/features/b/b.settings.tsx (contribution)",
    ]);
    const list = tree({
      "web/src/features/a/a.settings.tsx":
        'export const contributions = [{ id: "a", order: 10, Section: A }];\n',
    });
    expect(await errorsOf(settingsKind, list)).toEqual([
      "web/src/features/a/a.settings.tsx: a section file exports one contribution, not a list",
    ]);
  });
});

test("ids.generated.ts holds the draft store names, the mount ids and the scopes, in the order of the kinds' files", async () => {
  const shell = ["draft-store", "mount", "scope", "settings-section", "write-kind"];
  const kinds = (await loadKinds()).filter((kind) => shell.includes(kind.name));
  expect(kinds.map((kind) => kind.name)).toEqual(shell);
  const root = tree({
    "web/src/features/a/a.scope.ts":
      'export const contribution = { id: "a", label: "A", order: 1 };\n',
    "web/src/features/a/a.mount.tsx":
      'export const contribution = { id: "a", order: 1, place: "overlay", Mount: A };\n',
    "web/src/features/a/a-drafts.ts":
      'export const aDraftStore = defineDraftStore({ id: "a", names: ["a"], reset });\n',
  });
  const text = (await renderIndex({ kinds, packageDir: root })).modules.get(
    "web/src/contributions/ids.generated.ts"
  );
  const at = ["DRAFT_STORE_NAMES", "SHELL_MOUNT_IDS", "SCOPES"].map(
    (name) => text?.indexOf(`export const ${name} = [`) ?? -1
  );
  expect(at.every((index) => index >= 0)).toBe(true);
  expect([...at].sort((a, b) => a - b)).toEqual(at);
});
