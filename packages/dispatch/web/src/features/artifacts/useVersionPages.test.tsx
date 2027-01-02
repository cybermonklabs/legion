import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { Version } from "@legion/contracts";
import { onlineManager, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { artifact } from "../../__tests__/proof-document";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import type { Result } from "../../api/paths";
import { DispatchQueryClient } from "../../api/query-client";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { SpecToolbar } from "../issue/SpecToolbar";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { ArtifactHeader } from "./ArtifactHeader";
import { useVersionPages } from "./useVersionPages";

type VersionPage = Result<"/api/v2/artifacts/{id}/versions", "get">;

const version = (number: number): Version => ({
  authors: [{ id: "alice", kind: "user" }],
  created_at: "2026-09-10T00:00:00Z",
  named: false,
  number,
  summary: null,
});

const NEWEST: VersionPage = { items: [version(4), version(3)], limit: 2, offset: 0, total: 4 };
const OLDEST: VersionPage = { items: [version(2), version(1)], limit: 2, offset: 2, total: 4 };

const toolbar: DocumentToolbar = {
  artifactId: artifact.id,
  connection: "connected",
  copyBlockLink: async () => true,
  isNamingVersion: false,
  pending: undefined,
  requestNamedVersion: () => {},
  versionCount: 4,
  versions: [version(4)],
};

const PICKERS: readonly (readonly [string, () => ReactNode])[] = [
  [
    "the artifact's header",
    () => (
      <ArtifactHeader
        artifact={artifact}
        highlight={false}
        read={["artifact", artifact.id]}
        showVersionPicker
        toolbar={toolbar}
        version={undefined}
      >
        <p>the document</p>
      </ArtifactHeader>
    ),
  ],
  [
    "the Spec tab's toolbar",
    () => (
      <SpecToolbar
        isClosed={false}
        onShowDiffChange={() => {}}
        onVersionChange={() => {}}
        reference={{ key: "CORE-1", kind: "spec" }}
        showDiff={false}
        toolbar={toolbar}
        version={undefined}
      />
    ),
  ],
];

let client: DispatchQueryClient;
let read: Mock<typeof api.listArtifactVersions>;
let stopFixup: () => void;

beforeEach(() => {
  client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  read = spyOn(api, "listArtifactVersions");
  stopFixup = emulateChromiumFocusFixup();
});

afterEach(() => {
  cleanup();
  client.clear();
  read.mockRestore();
  stopFixup();
});

async function openVersions(picker: () => ReactNode, name: string) {
  const user = userEvent.setup();
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main>{picker()}</main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const trigger = screen.getByRole("button", { name: /^Version/ });
  await user.click(trigger);
  return { button: await screen.findByRole("button", { name }), trigger, user };
}

function holdRead() {
  const answer = Promise.withResolvers<VersionPage>();
  read.mockClear();
  read.mockReturnValue(answer.promise);
  return async (page: VersionPage) => {
    await act(async () => answer.resolve(page));
    await afterFrameAndTasks();
  };
}

const sent = () => read.mock.calls.length;

test.each(PICKERS)(
  "in %s, Retry loading versions stays while its read is out, sends one read for two presses, and keeps the focus as the button of the next page",
  async (_where, picker) => {
    read.mockRejectedValue(noAnswer());
    const { button, user } = await openVersions(picker, "Retry loading versions");
    const answer = holdRead();
    await pressHeld(user, button, { name: "Retry", sent });
    expect(button).toHaveTextContent("Loading versions…");

    await answer(NEWEST);
    expect(button).toHaveTextContent("Load older versions");
    expect(button).not.toHaveAttribute("aria-disabled");
    expect(focusedName(button, "Load older versions")).toBe("Load older versions");
  }
);

test.each(PICKERS)(
  "in %s, Load older versions stays while its read is out, sends one read for two presses, and gives the focus to the open list's search, whose keys work, once no version is left to load",
  async (_where, picker) => {
    read.mockResolvedValue(NEWEST);
    const { button, trigger, user } = await openVersions(picker, "Load older versions");
    const answer = holdRead();
    await pressHeld(user, button, { name: "Load older versions", sent });
    expect(button).toHaveTextContent("Loading versions…");

    await answer(OLDEST);
    expect(button).not.toBeInTheDocument();
    const search = screen.getByRole("combobox", { name: "Search versions" });
    expect(focusedName(search, "the list's search")).toBe("the list's search");
    await user.keyboard("{ArrowUp}");
    expect(search).toHaveAttribute(
      "aria-activedescendant",
      screen.getByRole("option", { name: "Version 1" }).id
    );
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(focusedName(trigger, "the list's trigger")).toBe("the list's trigger");
  }
);

test.each(PICKERS)(
  "in %s, Retry loading versions pressed with a key gives the focus to the open list's search once Dispatch refuses the read and takes it away",
  async (_where, picker) => {
    read.mockRejectedValue(noAnswer());
    const { button, user } = await openVersions(picker, "Retry loading versions");
    read.mockRejectedValue(refusal());
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(button).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load older versions.");
    expect(screen.getByRole("combobox", { name: "Search versions" })).toHaveFocus();
  }
);

test("Load older versions pressed with no network is held, and reads once when the network is back", async () => {
  read.mockResolvedValue(NEWEST);
  const [, picker] = PICKERS[0] as (typeof PICKERS)[number];
  const { button, user } = await openVersions(picker, "Load older versions");
  read.mockClear();
  read.mockResolvedValue(OLDEST);
  try {
    act(() => onlineManager.setOnline(false));
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(heldNotDisabled(button as HTMLButtonElement, "Load older versions")).toBe(true);
    expect(button).toHaveTextContent("Loading versions…");
    await user.keyboard("{Enter}");
    expect(focusedName(button, "Load older versions")).toBe("Load older versions");
    expect(sent()).toBe(0);
  } finally {
    await act(async () => onlineManager.setOnline(true));
  }
  await waitFor(() => expect(button).not.toBeInTheDocument());
  expect(sent()).toBe(1);
});

test.each([
  ["a whole list", 2],
  ["a list with more pages", 100],
])(
  "Retry loading versions reads the versions again after a later read of %s failed",
  async (_list, total) => {
    read.mockResolvedValue({ ...NEWEST, total });
    const user = userEvent.setup();
    const [, picker] = PICKERS[1] as (typeof PICKERS)[number];
    render(
      <QueryClientProvider client={client}>
        <main>{picker()}</main>
      </QueryClientProvider>
    );
    await user.click(screen.getByRole("button", { name: /^Version/ }));
    await screen.findByRole("option", { name: "Version 3" });
    read.mockRejectedValue(noAnswer());
    await act(() => client.refetchQueries({ queryKey: ["artifact", artifact.id, "versions"] }));
    const retry = await screen.findByRole("button", { name: "Retry loading versions" });
    read.mockClear();
    read.mockResolvedValue({ ...NEWEST, total });
    await user.click(retry);
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Retry loading versions" })).toBeNull()
    );
    expect(read.mock.calls.map(([id, offset]) => [id, offset])).toEqual([[artifact.id, 0]]);
  }
);

test("Retry loading versions retries a next-page-only failure at its offset", async () => {
  read.mockResolvedValue(NEWEST);
  const [, picker] = PICKERS[0] as (typeof PICKERS)[number];
  const { button, user } = await openVersions(picker, "Load older versions");
  read.mockRejectedValue(noAnswer());
  await user.click(button);
  const retry = await screen.findByRole("button", { name: "Retry loading versions" });
  read.mockClear();
  read.mockResolvedValue(OLDEST);
  await user.click(retry);
  await screen.findByRole("option", { name: "Version 1" });
  await waitFor(() =>
    expect(screen.queryByRole("button", { name: "Retry loading versions" }) === null).toBe(true)
  );
  expect(read.mock.calls.map(([id, offset]) => [id, offset])).toEqual([[artifact.id, 2]]);
});

const NONE: readonly Version[] = [];

function Versions(): ReactNode {
  return useVersionPages("spec", 2, NONE, true).afterOptions;
}

test("older versions that Dispatch refuses are named, with no Retry", async () => {
  read.mockRejectedValue(new ApiError(403, { code: "FORBIDDEN", error: "no" }));
  const view = renderWithQueries(<Versions />);
  try {
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load older versions.");
    expect(screen.queryByText("Retry loading versions")).toBeNull();
  } finally {
    view.unmount();
  }
});
