/** States of `e2e/keyboard-palette.stub.e2e.ts`, each the file's own seed through the API, one
 *  write after another so every key is the one its place gives it:
 *
 *  - `keyboard-palette`: the projects `CORE` and `OPS`, and one issue of `CORE` per row that opens
 *    one, each keeping the title it was written with. The reader already holds the read mark of
 *    Panel toggles' spec at the version its Spec tab shows, so the Shift+S row's page, which loads
 *    that spec twice, sends none and reads back nothing it wrote.
 *  - `keyboard-palette-search-fault`: a server whose search results read fails, which the
 *    server's fault point `search-results` makes it do (`PUT /api/v1/_test/faults/search-results`,
 *    which the value test clears between states).
 *  - `keyboard-palette-inbox`: one question in the Inbox, for the rows that open the palette over
 *    a row in hand.
 *  - `keyboard-palette-board` and `keyboard-palette-list`: one issue in one project.
 *  - `keyboard-palette-architecture` and `keyboard-palette-nested-architecture`: `CORE` with one
 *    architecture source in the fake GitHub, holding one component or that component with a child.
 *    The sync is the seed's own check that the components reached the project.
 *
 *  The states whose rows search wait until the server's search items worker has indexed their
 *  whole seed (`seed.searchItemsCurrent`), so the first search reads all of it. */
import { writeFaultPoint } from "../faults";
import { defineState, type StateHarness } from "../types";

export interface KeyboardPaletteScene {
  readonly astrolabe: string;
  readonly compactMargin: string;
  readonly documents: string;
  readonly failedSearch: string;
  readonly longList: string;
  readonly openers: string;
  readonly panels: string;
  readonly project: string;
  readonly railSearch: string;
  readonly shortWindow: string;
  readonly shrinkingWindow: string;
}

export const keyboardPaletteState = defineState({
  id: "keyboard-palette",
  fixed: {
    astrolabe: "CORE-1",
    astrolabeSpecId: "be132666-0c41-425c-83c5-b64f12bca8d0",
    compactMargin: "CORE-2",
    compactMarginSpecId: "eee3bd23-2cb8-4494-8ed5-2790bfc4502c",
    documents: "CORE-3",
    documentsSpecId: "355c204f-42ff-4285-99a2-f7de5aa60d26",
    failedSearch: "CORE-4",
    failedSearchSpecId: "d3432603-0c1d-4dde-acf3-72569d7c98ad",
    longList: "CORE-5",
    longListSpecId: "ddff218e-ffbc-400a-8ea5-ca45af2aeba0",
    openers: "CORE-6",
    openersSpecId: "2ccd6964-fc4e-4eb3-bb20-1b63b7cdd9f2",
    panels: "CORE-7",
    panelsSpecId: "50ebb0b5-91f3-45d2-a14d-ccbcdbf99191",
    railSearch: "CORE-8",
    railSearchSpecId: "79c45d8e-1d25-4085-8134-a50db64de524",
    shortWindow: "CORE-9",
    shortWindowSpecId: "a37c45af-d72d-421f-965d-dcb83c9e56e1",
    shrinkingWindow: "CORE-10",
    shrinkingWindowSpecId: "9cfc3a1e-d74a-4883-9f72-6ae0d62beeb0",
  },
  scene: (ids): KeyboardPaletteScene => ({
    astrolabe: ids.astrolabe,
    compactMargin: ids.compactMargin,
    documents: ids.documents,
    failedSearch: ids.failedSearch,
    longList: ids.longList,
    openers: ids.openers,
    panels: ids.panels,
    project: "CORE",
    railSearch: ids.railSearch,
    shortWindow: ids.shortWindow,
    shrinkingWindow: ids.shrinkingWindow,
  }),
  make: async ({ api, seed }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    await api.createProject({ key: "OPS", name: "Operations" });
    const issue = (title: string) => api.createIssue({ project: "CORE", title });
    const astrolabe = await issue("Astrolabe calibration");
    const compactMargin = await issue("Compact margin");
    const documents = await issue("Documents from an issue");
    const failedSearch = await issue("Failed palette search");
    const longList = await issue("Long list");
    const openers = await issue("Openers");
    const panels = await issue("Panel toggles");
    const railSearch = await issue("Rail search");
    const shortWindow = await issue("Short window");
    const shrinkingWindow = await issue("Shrinking window");
    // The mark Panel toggles' Spec tab would send, made first so its page sends none.
    await api.putDocumentRead(
      panels.primary_artifact_id,
      await api.latestVersion(panels.primary_artifact_id)
    );
    await seed.searchItemsCurrent();
    return {
      astrolabe: astrolabe.key,
      astrolabeSpecId: astrolabe.primary_artifact_id,
      compactMargin: compactMargin.key,
      compactMarginSpecId: compactMargin.primary_artifact_id,
      documents: documents.key,
      documentsSpecId: documents.primary_artifact_id,
      failedSearch: failedSearch.key,
      failedSearchSpecId: failedSearch.primary_artifact_id,
      longList: longList.key,
      longListSpecId: longList.primary_artifact_id,
      openers: openers.key,
      openersSpecId: openers.primary_artifact_id,
      panels: panels.key,
      panelsSpecId: panels.primary_artifact_id,
      railSearch: railSearch.key,
      railSearchSpecId: railSearch.primary_artifact_id,
      shortWindow: shortWindow.key,
      shortWindowSpecId: shortWindow.primary_artifact_id,
      shrinkingWindow: shrinkingWindow.key,
      shrinkingWindowSpecId: shrinkingWindow.primary_artifact_id,
    };
  },
});

/** A server whose search results read fails: the search routes answer their own 500 for it. */
export const keyboardPaletteSearchFaultState = defineState({
  id: "keyboard-palette-search-fault",
  fixed: {},
  scene: () => ({}),
  make: async ({ api }) => {
    await writeFaultPoint(api, "PUT", "search-results");
    return {};
  },
});

export interface KeyboardPaletteInboxScene {
  readonly askId: string;
  readonly issue: string;
}

export const keyboardPaletteInboxState = defineState({
  id: "keyboard-palette-inbox",
  fixed: {
    issue: "CORE-1",
    specId: "731b79da-38b9-4c9e-aad7-0d27b6b93b81",
    askId: "b8a1650c-2515-45b6-b57d-3a383c1733e1",
  },
  scene: (ids): KeyboardPaletteInboxScene => ({ askId: ids.askId, issue: ids.issue }),
  make: async ({ api, seed }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Inbox palette" });
    const ask = await api.createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      { actor: { id: "e2e-palette", kind: "session" }, as: "agent" }
    );
    await seed.searchItemsCurrent();
    return { issue: issue.key, specId: issue.primary_artifact_id, askId: ask.id };
  },
});

export interface KeyboardPaletteProjectScene {
  readonly issue: string;
  readonly project: string;
}

/** One issue of `CORE` titled `title`, the one card or row its row opens the palette over. */
async function oneIssue(api: StateHarness["api"], title: string) {
  await api.createProject({ key: "CORE", name: "Core" });
  const issue = await api.createIssue({ project: "CORE", title });
  return { issue: issue.key, specId: issue.primary_artifact_id };
}

export const keyboardPaletteBoardState = defineState({
  id: "keyboard-palette-board",
  fixed: { issue: "CORE-1", specId: "77d6ac42-b15c-4587-b0d5-b349d4c3743a" },
  scene: (ids): KeyboardPaletteProjectScene => ({ issue: ids.issue, project: "CORE" }),
  make: ({ api }) => oneIssue(api, "Board palette"),
});

export const keyboardPaletteListState = defineState({
  id: "keyboard-palette-list",
  fixed: { issue: "CORE-1", specId: "d2751ea7-cdc9-40d8-a185-95f92fa18215" },
  scene: (ids): KeyboardPaletteProjectScene => ({ issue: ids.issue, project: "CORE" }),
  make: ({ api }) => oneIssue(api, "List palette"),
});

export interface KeyboardPaletteArchitectureScene {
  readonly project: string;
}

/** The architecture source's repository and the component files it holds. */
export const ARCHITECTURE_REPO = "legion/arch";
const PLATFORM_FILE = "---\ntitle: Platform\n---\nEverything that runs.\n";
const WEB_FILE = "---\ntitle: Web\nparent: platform\n---\nThe SPA.\n";

/** `CORE`, its architecture source on `main` of the fake GitHub's repository holding `files`, and
 *  that source synced, which must find no error. */
async function architecture(
  { api, fakeGithub }: StateHarness,
  files: Readonly<Record<string, string>>
): Promise<Record<string, never>> {
  await api.createProject({ key: "CORE", name: "Core" });
  await fakeGithub.seedFakeGithub({
    [ARCHITECTURE_REPO]: { contents: "read", files: { ...files }, installation_id: 101 },
  });
  await api.putArchitectureSource("CORE", { branch: "main", repo: ARCHITECTURE_REPO });
  const synced = await api.syncArchitectureSource("CORE", ARCHITECTURE_REPO);
  if (synced.last_error !== null) {
    throw new Error(`the sync of ${ARCHITECTURE_REPO} into CORE failed: ${synced.last_error}`);
  }
  return {};
}

export const keyboardPaletteArchitectureState = defineState({
  id: "keyboard-palette-architecture",
  fixed: {},
  scene: (): KeyboardPaletteArchitectureScene => ({ project: "CORE" }),
  make: (harness) => architecture(harness, { "platform.md": PLATFORM_FILE }),
});

export const keyboardPaletteNestedArchitectureState = defineState({
  id: "keyboard-palette-nested-architecture",
  fixed: {},
  scene: (): KeyboardPaletteArchitectureScene => ({ project: "CORE" }),
  make: (harness) => architecture(harness, { "platform.md": PLATFORM_FILE, "web.md": WEB_FILE }),
});
