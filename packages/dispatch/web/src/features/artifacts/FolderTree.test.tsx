import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Artifact } from "@legion/contracts";
import type { FolderRemovalV2, FolderV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { ApiError, api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { ArtifactsTab } from "./ArtifactsTab";
import { CLOSED_ISSUE_DOCUMENT_REFUSAL } from "./CreateDocument";
import { noteShownDocument } from "./fold-store";
import { DOCUMENTS_DRAG_TYPE } from "./folder-tree";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function document(slug: string, at: string): Artifact {
  return {
    created_at: at,
    created_by: { id: "alice", kind: "user" },
    id: `id-${slug}`,
    issue_key: "CORE-1",
    kind: "doc",
    name: `${slug}.md`,
    primary: false,
    project: "CORE",
    ref_key: `CORE-1/${slug}`,
    session_id: null,
    slug,
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: at,
        named: false,
        number: 1,
        summary: null,
      },
    ],
  };
}

function folder(id: string, name: string, parent: string | null, documents: string[]): FolderV2 {
  return {
    created_at: "2026-12-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    documents,
    id,
    issue_key: "CORE-1",
    name,
    parent_id: parent,
    project: "CORE",
  };
}

const DOCUMENTS = [
  document("plan", "2026-12-05T00:00:00Z"),
  document("notes", "2026-12-04T00:00:00Z"),
  document("draft", "2026-12-03T00:00:00Z"),
  document("old-notes", "2026-12-02T00:00:00Z"),
];

const FOLDERS = [
  folder("f-research", "Research", null, ["id-old-notes"]),
  folder("f-deep", "Deep", "f-research", []),
  folder("f-archive", "Archive", null, []),
];

function page(items: readonly FolderV2[]) {
  return { items: [...items], limit: 200, offset: 0, total: items.length };
}

function renderTab({
  folders = FOLDERS,
  isClosed = false,
  search = "",
}: {
  folders?: readonly FolderV2[];
  isClosed?: boolean;
  search?: string;
} = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  let held = folders;
  const spies = [
    spyOn(api, "listArtifacts").mockResolvedValue(DOCUMENTS),
    spyOn(api, "getIssueReferences").mockResolvedValue({
      linked_from: [],
      links: [],
      members: [],
      truncated: false,
    }),
    spyOn(api, "listFolders").mockImplementation(async () => page(held)),
  ];
  const view = render(
    <MemoryRouter
      initialEntries={[`${buildIssuePath({ key: "CORE-1", kind: "artifacts" })}${search}`]}
    >
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ArtifactsTab isClosed={isClosed} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>,
    { container: globalThis.document.body.appendChild(globalThis.document.createElement("main")) }
  );
  return {
    done: () => {
      view.unmount();
      for (const spy of spies) spy.mockRestore();
    },
    hold: (next: readonly FolderV2[]) => {
      held = next;
    },
  };
}

const folderRow = (id: string) => screen.getByTestId(`folder-${id}`);
const fold = (name: string) =>
  screen.getByRole("button", { expanded: false, name: new RegExp(`^${name}`) });
const menuOf = (row: HTMLElement) =>
  within(row).getAllByRole("button", { name: "More actions" })[0] as HTMLElement;

async function choose(user: UserEvent, row: HTMLElement, item: string): Promise<void> {
  await user.click(menuOf(row));
  await user.click(await screen.findByRole("menuitem", { name: item }));
}

function drag(
  target: Element,
  type: "dragover" | "dragstart" | "drop",
  dataTransfer: object
): void {
  const event = new Event(type, { bubbles: true, cancelable: true });
  Object.defineProperty(event, "dataTransfer", { value: dataTransfer });
  act(() => {
    target.dispatchEvent(event);
  });
}

test("the tab draws each folder folded with what it holds, before the documents at the top", async () => {
  const tab = renderTab();
  try {
    await screen.findByTestId("folder-f-research");
    const rows = [...globalThis.document.querySelectorAll("[data-tree-row]")].map((row) =>
      row.getAttribute("data-tree-row")
    );
    expect(rows).toEqual(["f-archive", "f-research", "id-plan", "id-notes", "id-draft"]);
    expect(
      within(folderRow("f-research")).getByRole("button", { name: /^Research/ })
    ).toHaveAttribute("aria-expanded", "false");
    expect(folderRow("f-research")).toHaveTextContent("1 folder and 1 document");
    expect(folderRow("f-archive")).toHaveTextContent("Empty");
    expect(screen.queryByTestId("artifact-old-notes")).toBeNull();
  } finally {
    tab.done();
  }
});

test("a row holds its actions in one More actions menu and no action button of its own", async () => {
  const user = userEvent.setup();
  const tab = renderTab();
  try {
    const planRow = await screen.findByTestId("artifact-plan");
    const documentButtons = within(planRow).getAllByRole("button");
    expect(documentButtons).toHaveLength(2);
    expect(documentButtons[0]).toBe(
      within(planRow).getByRole("button", { name: "Drag plan.md into a folder" })
    );
    expect(documentButtons[1]).toBe(within(planRow).getByRole("button", { name: "More actions" }));
    expect(within(planRow).getAllByRole("link")).toHaveLength(1);
    const folder = folderRow("f-archive");
    const folderButtons = within(folder).getAllByRole("button");
    expect(folderButtons).toHaveLength(3);
    expect(folderButtons[1]).toBe(within(folder).getByRole("button", { name: /^Archive/ }));
    expect(folderButtons[2]).toBe(within(folder).getByRole("button", { name: "More actions" }));

    await user.click(menuOf(planRow));
    const menu = await screen.findByRole("menu", { name: "More actions" });
    expect(
      within(menu)
        .getAllByRole("menuitem")
        .map((item) => item.textContent)
    ).toEqual(["Move", "Download version 1", "Copy reference", "Delete"]);
    expect(within(menu).getByRole("menuitem", { name: "Download version 1" })).toHaveAttribute(
      "href",
      "/api/v2/artifacts/id-plan/versions/1?download=true"
    );
    await user.keyboard("{Escape}");
    await user.click(menuOf(folder));
    expect(
      within(await screen.findByRole("menu", { name: "More actions" }))
        .getAllByRole("menuitem")
        .map((item) => item.textContent)
    ).toEqual(["Rename", "Move", "Delete"]);
  } finally {
    tab.done();
  }
});

test("Shift+F10 and the Menu key open the focused row's menu, Enter still folds, and the focus comes back to the row's menu button", async () => {
  const user = userEvent.setup();
  const tab = renderTab();
  try {
    await screen.findByTestId("folder-f-research");
    const research = fold("Research");
    act(() => research.focus());
    await user.keyboard("{Shift>}{F10}{/Shift}");
    const menu = await screen.findByRole("menu", { name: "More actions" });
    expect(within(menu).getByRole("menuitem", { name: "Rename" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(menuOf(folderRow("f-research"))).toHaveFocus();

    act(() => research.focus());
    await user.keyboard("{Enter}");
    expect(research).toHaveAttribute("aria-expanded", "true");
    expect(screen.queryByRole("menu")).toBeNull();

    const plan = screen.getByTestId("artifact-plan");
    act(() => within(plan).getByRole("checkbox", { name: "Select plan.md" }).focus());
    await user.keyboard("{ContextMenu}");
    const rowMenu = await screen.findByRole("menu", { name: "More actions" });
    expect(within(rowMenu).getByRole("menuitem", { name: "Move" })).toHaveFocus();
    await user.keyboard("{Enter}");
    const chooser = screen.getByRole("dialog", { name: "Move 1 document" });
    expect(chooser).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
    await waitFor(() => expect(menuOf(plan)).toHaveFocus());
  } finally {
    tab.done();
  }
});

test("a touch screen's rows and a phone's rows carry no grip, and Move stays in each row's menu", async () => {
  const user = userEvent.setup();
  const { happyDOM, innerWidth } = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const matchMedia = window.matchMedia;
  window.matchMedia = ((query: string) => ({
    ...matchMedia.call(window, query),
    addEventListener: () => undefined,
    matches: query.includes("(pointer: fine)") ? false : matchMedia.call(window, query).matches,
    removeEventListener: () => undefined,
  })) as typeof window.matchMedia;
  let tab = renderTab();
  try {
    await screen.findByTestId("artifact-plan");
    expect(screen.queryAllByRole("button", { name: /^Drag / })).toEqual([]);
    await choose(user, screen.getByTestId("artifact-plan"), "Move");
    expect(screen.getByRole("dialog", { name: "Move 1 document" })).toBeInTheDocument();
    tab.done();
    window.matchMedia = matchMedia;
    happyDOM.setViewport({ width: 390 });
    expect(window.matchMedia("(pointer: fine)").matches).toBe(true);
    tab = renderTab();
    await screen.findByTestId("artifact-plan");
    expect(screen.queryAllByRole("button", { name: /^Drag / })).toEqual([]);
  } finally {
    tab.done();
    window.matchMedia = matchMedia;
    happyDOM.setViewport({ width: innerWidth });
  }
});

test("a fold control shows and hides its folder's rows alone, and the folds stay for the page's life", async () => {
  const user = userEvent.setup();
  let tab = renderTab();
  try {
    await screen.findByTestId("folder-f-research");
    const research = fold("Research");
    await user.click(research);
    expect(research).toHaveAttribute("aria-expanded", "true");
    expect(within(folderRow("f-research")).getByTestId("artifact-old-notes")).toBeInTheDocument();
    expect(within(folderRow("f-research")).getByTestId("folder-f-deep")).toBeInTheDocument();
    expect(fold("Archive")).toHaveAttribute("aria-expanded", "false");
    tab.done();
    tab = renderTab();
    await screen.findByTestId("artifact-old-notes");
    await user.click(screen.getByRole("button", { expanded: true, name: /^Research/ }));
    expect(screen.queryByTestId("artifact-old-notes")).toBeNull();
    expect(screen.getByRole("button", { name: /^Research/ })).toHaveFocus();
  } finally {
    tab.done();
  }
});

test("New folder asks for a name, Escape takes it back, and Enter writes one folder at the top", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<FolderV2>();
  const createFolder = spyOn(api, "createFolder").mockReturnValue(answer.promise);
  const tab = renderTab();
  try {
    await screen.findByTestId("folder-f-research");
    await user.click(screen.getByRole("button", { name: "New folder" }));
    const name = screen.getByRole("textbox", { name: "Folder name" });
    expect(name).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("textbox", { name: "Folder name" })).toBeNull();
    expect(createFolder).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "New folder" }));
    await user.type(screen.getByRole("textbox", { name: "Folder name" }), "Designs{Enter}");
    expect(createFolder).toHaveBeenCalledTimes(1);
    expect(createFolder.mock.calls[0]?.[0]).toEqual({
      issue: "CORE-1",
      name: "Designs",
      parent_id: null,
    });
    expect(screen.getByRole("button", { name: "Creating…" })).toHaveAttribute("aria-busy", "true");
    const made = folder("f-designs", "Designs", null, []);
    tab.hold([...FOLDERS, made]);
    await act(async () => answer.resolve(made));
    expect(await screen.findByTestId("folder-f-designs")).toBeInTheDocument();
    expect(screen.queryByRole("textbox", { name: "Folder name" })).toBeNull();
  } finally {
    tab.done();
    createFolder.mockRestore();
  }
});

test("Rename opens the name in place, keeps the draft and shows the server's sentence when it is refused", async () => {
  const user = userEvent.setup();
  const changeFolder = spyOn(api, "changeFolder").mockRejectedValue(
    new ApiError(400, {
      code: "INVALID_FOLDER",
      error: "A folder name holds at most 200 characters.",
    })
  );
  const tab = renderTab();
  try {
    await screen.findByTestId("folder-f-archive");
    await choose(user, folderRow("f-archive"), "Rename");
    const box = within(folderRow("f-archive")).getByRole("textbox", { name: "Folder name" });
    expect(box).toHaveValue("Archive");
    await user.keyboard("{Escape}");
    expect(within(folderRow("f-archive")).queryByRole("textbox")).toBeNull();
    expect(changeFolder).not.toHaveBeenCalled();
    await waitFor(() => expect(menuOf(folderRow("f-archive"))).toHaveFocus());

    await choose(user, folderRow("f-archive"), "Rename");
    const again = within(folderRow("f-archive")).getByRole("textbox", { name: "Folder name" });
    await user.clear(again);
    await user.type(again, "Old things{Enter}");
    await waitFor(() => expect(changeFolder).toHaveBeenCalledTimes(1));
    expect(changeFolder.mock.calls[0]?.slice(0, 2)).toEqual(["f-archive", { name: "Old things" }]);
    expect(await within(folderRow("f-archive")).findByRole("alert")).toHaveTextContent(
      "A folder name holds at most 200 characters."
    );
    expect(
      within(folderRow("f-archive")).getByRole("textbox", { name: "Folder name" })
    ).toHaveValue("Old things");
  } finally {
    tab.done();
    changeFolder.mockRestore();
  }
});

test("two checked documents move into a folder with one Move, one write each, and the selection ends", async () => {
  const user = userEvent.setup();
  const placeArtifact = spyOn(api, "placeArtifact").mockImplementation(async (id, folderId) => ({
    artifact_id: id,
    folder_id: folderId,
    issue_key: "CORE-1",
  }));
  const tab = renderTab();
  try {
    await screen.findByTestId("artifact-plan");
    await user.click(screen.getByRole("checkbox", { name: "Select plan.md" }));
    await user.click(screen.getByRole("checkbox", { name: "Select notes.md" }));
    const bar = screen.getByRole("toolbar", { name: "Selected documents and folders" });
    expect(bar).toHaveTextContent("2 documents selected");
    await user.click(within(bar).getByRole("button", { name: "Move" }));
    const chooser = screen.getByRole("dialog", { name: "Move 2 documents" });
    const choices = within(chooser)
      .getAllByRole("radio")
      .map((radio) => radio.closest("label")?.textContent);
    expect(choices).toEqual(["Top of the list", "Archive", "Research", "Research / Deep"]);
    await user.click(within(chooser).getByRole("radio", { name: "Research / Deep" }));
    tab.hold([
      FOLDERS[0] as FolderV2,
      folder("f-deep", "Deep", "f-research", ["id-plan", "id-notes"]),
      FOLDERS[2] as FolderV2,
    ]);
    await user.click(within(chooser).getByRole("button", { name: "Move" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(placeArtifact.mock.calls.map((call) => call.slice(0, 2)).sort()).toEqual([
      ["id-notes", "f-deep"],
      ["id-plan", "f-deep"],
    ]);
    expect(screen.queryByRole("toolbar", { name: "Selected documents and folders" })).toBeNull();
    expect(screen.getByRole("button", { name: /^Research/ })).toHaveAttribute(
      "aria-expanded",
      "true"
    );
    expect(within(folderRow("f-deep")).getByTestId("artifact-plan")).toBeInTheDocument();
  } finally {
    tab.done();
    placeArtifact.mockRestore();
  }
});

test("a folder's Move offers no place inside it, and a refusal keeps the chooser open with the server's sentence", async () => {
  const user = userEvent.setup();
  const changeFolder = spyOn(api, "changeFolder").mockRejectedValue(
    new ApiError(409, { code: "FOLDER_TOO_DEEP", error: "A folder stands at most 8 levels deep." })
  );
  const tab = renderTab();
  try {
    await screen.findByTestId("folder-f-research");
    await choose(user, folderRow("f-research"), "Move");
    const chooser = screen.getByRole("dialog", { name: "Move 1 folder" });
    expect(
      within(chooser)
        .getAllByRole("radio")
        .map((radio) => radio.closest("label")?.textContent)
    ).toEqual(["Top of the list", "Archive"]);
    await user.click(within(chooser).getByRole("radio", { name: "Archive" }));
    await user.click(within(chooser).getByRole("button", { name: "Move" }));
    expect(await within(chooser).findByRole("alert")).toHaveTextContent(
      "A folder stands at most 8 levels deep."
    );
    expect(changeFolder.mock.calls[0]?.slice(0, 2)).toEqual([
      "f-research",
      { parent_id: "f-archive" },
    ]);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    tab.done();
    changeFolder.mockRestore();
  }
});

test("Delete writes at once and the folder's rows stand in its parent", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<FolderRemovalV2>();
  const deleteFolder = spyOn(api, "deleteFolder").mockReturnValue(answer.promise);
  const tab = renderTab();
  try {
    await screen.findByTestId("folder-f-research");
    await choose(user, folderRow("f-research"), "Delete");
    expect(deleteFolder).toHaveBeenCalledTimes(1);
    expect(deleteFolder.mock.calls[0]?.[0]).toBe("f-research");
    await user.click(menuOf(folderRow("f-research")));
    expect(await screen.findByRole("menuitem", { name: "Deleting…" })).toHaveAttribute(
      "aria-busy",
      "true"
    );
    await user.keyboard("{Escape}");
    tab.hold([folder("f-deep", "Deep", null, ["id-old-notes"]), FOLDERS[2] as FolderV2]);
    await act(async () =>
      answer.resolve({
        folder: FOLDERS[0] as FolderV2,
        moved_documents: ["id-old-notes"],
        moved_folders: ["f-deep"],
        parent_id: null,
      })
    );
    await waitFor(() => expect(screen.queryByTestId("folder-f-research")).toBeNull());
    expect(screen.getByTestId("folder-f-deep")).toBeInTheDocument();
  } finally {
    tab.done();
    deleteFolder.mockRestore();
  }
});

test("a closed issue's folders still fold and select, and each folder write answers with the closed issue's sentence", async () => {
  const user = userEvent.setup();
  const writes = [
    spyOn(api, "createFolder"),
    spyOn(api, "changeFolder"),
    spyOn(api, "deleteFolder"),
    spyOn(api, "placeArtifact"),
  ];
  const tab = renderTab({ isClosed: true });
  try {
    await screen.findByTestId("folder-f-research");
    await user.click(menuOf(folderRow("f-research")));
    const menu = await screen.findByRole("menu", { name: "More actions" });
    for (const name of ["Rename", "Move", "Delete"]) {
      const control = within(menu).getByRole("menuitem", { name });
      expect(control).toHaveAttribute("aria-disabled", "true");
      expect(control).toHaveAccessibleDescription(CLOSED_ISSUE_DOCUMENT_REFUSAL);
      await user.click(control);
    }
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "New folder" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    await user.click(fold("Research"));
    expect(screen.getByTestId("artifact-old-notes")).toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Select plan.md" }));
    expect(
      screen.getByRole("toolbar", { name: "Selected documents and folders" })
    ).toBeInTheDocument();
    for (const write of writes) expect(write).not.toHaveBeenCalled();
  } finally {
    tab.done();
    for (const write of writes) write.mockRestore();
  }
});

test("a filter draws matching documents and folders as one flat list with each row's path, also inside a folded folder", async () => {
  const tab = renderTab({ search: "?q=notes" });
  try {
    await screen.findByTestId("artifact-old-notes");
    expect(screen.getByTestId("artifact-old-notes")).toHaveTextContent("In Research");
    expect(screen.getByTestId("artifact-notes")).toHaveTextContent("At the top of the list");
    expect(screen.queryByTestId("artifact-plan")).toBeNull();
    expect(
      screen
        .queryAllByRole("button", { expanded: false })
        .filter((button) => button.getAttribute("aria-haspopup") !== "menu")
    ).toEqual([]);
  } finally {
    tab.done();
  }
});

test("on a fine pointer a row's grip drags it onto a folder, and a file dragged from outside still uploads", async () => {
  const placeArtifact = spyOn(api, "placeArtifact").mockImplementation(async (id, folderId) => ({
    artifact_id: id,
    folder_id: folderId,
    issue_key: "CORE-1",
  }));
  const tab = renderTab();
  try {
    await screen.findByTestId("artifact-plan");
    expect(window.matchMedia("(pointer: fine)").matches).toBe(true);
    const grip = screen.getByRole("button", { name: "Drag plan.md into a folder" });
    expect(grip).toHaveAttribute("tabindex", "-1");
    const types: string[] = [];
    const dataTransfer = {
      dropEffect: "none",
      effectAllowed: "all",
      files: [],
      setData: (type: string) => types.push(type),
      types,
    };
    drag(grip, "dragstart", dataTransfer);
    expect(types).toEqual([DOCUMENTS_DRAG_TYPE]);
    const target = folderRow("f-archive").querySelector("[data-folder-target]") as HTMLElement;
    const research = folderRow("f-research").querySelector("[data-folder-target]");
    expect(research).not.toBeNull();
    drag(target, "dragover", dataTransfer);
    drag(target, "drop", dataTransfer);
    await waitFor(() => expect(placeArtifact).toHaveBeenCalledTimes(1));
    expect(placeArtifact.mock.calls[0]?.slice(0, 2)).toEqual(["id-plan", "f-archive"]);

    const file = new File(["png"], "late.png", { type: "image/png" });
    drag(
      screen.getByRole("button", { name: "Drag notes.md into a folder" }),
      "dragstart",
      dataTransfer
    );
    drag(screen.getByTestId("artifact-draft"), "drop", { ...dataTransfer, files: [file] });
    expect(screen.queryByText("late.png")).toBeNull();
    expect(placeArtifact).toHaveBeenCalledTimes(1);
    drag(screen.getByTestId("artifact-draft"), "drop", { files: [file], types: ["Files"] });
    expect(await screen.findByText("late.png")).toBeInTheDocument();
  } finally {
    tab.done();
    placeArtifact.mockRestore();
  }
});

test("a filed document the reader comes back from stands unfolded in its folder with the focus on its link", async () => {
  noteShownDocument("CORE-1", "id-old-notes");
  const tab = renderTab();
  try {
    const row = await screen.findByTestId("artifact-old-notes");
    expect(screen.getByRole("button", { name: /^Research/ })).toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await waitFor(() => expect(within(row).getAllByRole("link")[0]).toHaveFocus());
    expect(screen.getByRole("button", { name: /^Deep/ })).toHaveAttribute("aria-expanded", "false");
  } finally {
    tab.done();
  }
});

test("a document at the top that the reader comes back from unfolds nothing", async () => {
  noteShownDocument("CORE-1", "id-plan");
  const tab = renderTab();
  try {
    await screen.findByTestId("artifact-plan");
    expect(screen.queryByRole("button", { expanded: true })).toBeNull();
  } finally {
    tab.done();
  }
});
