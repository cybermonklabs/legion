import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { openList, pick, pickNamed, rows } from "../../__tests__/list-picks";
import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import type { Artifact, IssueDetails, Version } from "../../api/types";
import { pageFailedText, pageStateText, successText } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { PHONE_WIDTH } from "../margin/margin-fixture";
import { parseIssuePath } from "../refs/page-routes";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { OutlineSheet } from "./contents-frame";
import { artifact, issueDetails } from "./decisions-filter/decisions-fixtures";
import { NoTooltips } from "./NoTooltips";
import { shortDay } from "./node-time";
import { CONTROL_LABELS } from "./page-words";
import type { SlotProps } from "./slot-props";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import {
  DocumentToolbarsProvider,
  useDocumentToolbars,
  useToolbarSink,
} from "./useDocumentToolbars";
import { VersionControl } from "./VersionControl";
import { useViewRowTools } from "./view-row-tools";

const spec = {
  approval: { latest_version: 1, state: "requested" },
  created_at: "2026-11-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-spec",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1",
  session_id: null,
  slug: "spec-md",
  versions: [],
} as unknown as Artifact;

function renderControl(copied: boolean) {
  const toolbar: DocumentToolbar = {
    connection: "connected",
    copyBlockLink: async () => copied,
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versions: [],
  };
  return render(
    <VersionControl
      artifact={spec}
      isClosed={false}
      onShowDiffChange={() => {}}
      onVersionChange={() => {}}
      showDiff={false}
      toolbar={toolbar}
      version={undefined}
    />
  );
}

test("the version control reports whether copying a document link succeeded", async () => {
  const user = userEvent.setup();
  for (const [copied, message] of [
    [true, "Copied"],
    [false, "Copy failed - select the text"],
  ] as const) {
    const view = renderControl(copied);
    try {
      await user.click(screen.getByRole("button", { name: "Copy link to block" }));
      expect((await screen.findByText(message)).textContent).toBe(message);
    } finally {
      view.unmount();
    }
  }
});

// Part N's R13: the page draws only its own colours, so the line a copy leaves is in the page's
// passed green or its failed red, and not in today's emerald or rose.
test("the version control says what became of a copy in the page's colours", async () => {
  const user = userEvent.setup();
  for (const [copied, message, colour, today] of [
    [true, "Copied", pageStateText.passed, successText],
    [false, "Copy failed - select the text", pageFailedText, dangerText],
  ] as const) {
    const view = renderControl(copied);
    try {
      await user.click(screen.getByRole("button", { name: "Copy link to block" }));
      const line = await screen.findByText(message);
      expect(line).toHaveClass(colour);
      for (const name of today.split(" ")) expect(line).not.toHaveClass(name);
    } finally {
      view.unmount();
    }
  }
});

// No approval beside the filters: the approval entries stay in the identity block
// (the root spec's R31).
test("the version control draws no approval", () => {
  const view = renderControl(true);
  try {
    expect(screen.queryByRole("button", { name: /^Approve/ })).toBeNull();
    expect(view.container.textContent ?? "").not.toMatch(/approv/i);
  } finally {
    view.unmount();
  }
});

/** The issue's own read, as the page holds it while the control is drawn: the read Name version
 *  waits for once its write lands. */
function IssueRead(): ReactNode {
  useQuery(issueQuery("CORE-1"));
  return null;
}

// ST-6 for the control's own naming, with no editor of the document on the page: inside
// `NoTooltips` the dialog stays open and busy after the write lands, so Enter sends nothing more,
// until the issue's read, whose documents' versions the picker lists, is in again. Then it closes
// and the focus goes once to Name version, which stayed focusable meanwhile: refused with
// `aria-disabled`, never `disabled`, which would leave the dialog's close nothing to give it to.
test("with no editor on the page, Name version's dialog waits for the issue's read and gives the focus back once", async () => {
  const user = userEvent.setup();
  const unemulate = emulateChromiumFocusFixup();
  const write = Promise.withResolvers<Version>();
  const reread = Promise.withResolvers<IssueDetails>();
  const createArtifactVersion = spyOn(api, "createArtifactVersion").mockReturnValue(write.promise);
  const getIssue = spyOn(api, "getIssue")
    .mockResolvedValueOnce(issueDetails())
    .mockReturnValueOnce(reread.promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <NoTooltips>
        <IssueRead />
        <VersionControl
          artifact={spec}
          isClosed={false}
          onShowDiffChange={() => {}}
          onVersionChange={() => {}}
          showDiff={false}
          toolbar={undefined}
          version={undefined}
        />
      </NoTooltips>
    </QueryClientProvider>
  );
  const moves: EventTarget[] = [];
  const noteMove = (event: FocusEvent) => {
    if (event.target !== null) moves.push(event.target);
  };
  try {
    await waitFor(() => expect(client.getQueryState(["issue", "CORE-1"])?.status).toBe("success"));
    const opener = screen.getByRole("button", { name: "Name version" });
    await user.click(opener);
    const dialog = await screen.findByRole("dialog", { name: "Name this version" });
    const box = within(dialog).getByLabelText("What changed?");
    await waitFor(() => expect(box).toHaveFocus());
    await user.keyboard("Settled the rollout{Enter}");
    await waitFor(() => expect(createArtifactVersion).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(opener).toHaveAttribute("aria-disabled", "true"));
    expect(opener).not.toBeDisabled();

    await act(async () =>
      write.resolve({
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-11-02T00:00:00Z",
        named: true,
        number: 1,
        summary: "Settled the rollout",
      })
    );
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));
    await user.keyboard("{Enter}");
    expect(createArtifactVersion).toHaveBeenCalledTimes(1);
    expect(dialog).toBeInTheDocument();
    expect(box).toHaveFocus();
    expect(box).toHaveAttribute("aria-busy", "true");
    expect(box).not.toBeDisabled();

    document.addEventListener("focusin", noteMove, true);
    await act(async () => reread.resolve(issueDetails()));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(opener).toHaveFocus();
    expect(moves).toEqual([opener]);
    expect(createArtifactVersion).toHaveBeenCalledTimes(1);
  } finally {
    document.removeEventListener("focusin", noteMove, true);
    view.unmount();
    unemulate();
    getIssue.mockRestore();
    createArtifactVersion.mockRestore();
  }
});

/** Version `number` of a document, named `summary` where one is given. */
function version(number: number, summary?: string): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: `2026-11-0${number}T00:00:00Z`,
    named: summary !== undefined,
    number,
    summary: summary ?? null,
  };
}

/** The picker's row for version `number` of `version`'s documents: its number, its summary where
 *  one is given, and the day `version` dates it, in the page's short form, which is read through
 *  the page's own `shortDay` so the row reads as the reader's clock and time zone draw it. */
function listed(number: number, summary?: string): string {
  const named = summary === undefined ? "" : ` — ${summary}`;
  return `Version ${number}${named} · ${shortDay(version(number).created_at)}`;
}

/** The issue's spec, with an approval requested of it, and the documents of the checks' and the
 *  plan's roles, and a document of no role, each with versions of its own. */
const SPEC = {
  ...artifact("artifact-spec", "spec", true),
  approval: { latest_version: 2, state: "requested" },
  versions: [version(1), version(2, "Settled the scope")],
} as unknown as Artifact;
const CHECKS = { ...artifact("artifact-checks", "verification-md"), versions: [version(1)] };
const PLAN = {
  ...artifact("artifact-plan", "plan-md"),
  versions: [version(1), version(2), version(3, "Split the work")],
};
const NOTES = {
  ...artifact("artifact-notes", "notes-md"),
  versions: [version(1, "First notes"), version(2)],
};
const ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [SPEC, CHECKS, PLAN, NOTES],
  plan_artifact_id: PLAN.id,
  verification_artifact_id: CHECKS.id,
};

/** An editor's controls, as an editor on the page reports them: connected, its versions the
 *  ones it has read, which can be newer than the issue's own read. */
function editorToolbar(versions: Version[], copied = true): DocumentToolbar {
  return {
    connection: "connected",
    copyBlockLink: async () => copied,
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versions,
  };
}

/** An editor of the document `artifactId` open on the page: it reports its controls through
 *  the page's one sink, as every editor on the page does (`useDocumentToolbars.ts`), the opened
 *  document's (`stage-landing.tsx`) and a row's alike. */
function OpenEditor({
  artifactId,
  toolbar,
}: {
  artifactId: string;
  toolbar: DocumentToolbar;
}): null {
  const sink = useToolbarSink();
  useEffect(() => {
    const report = sink(artifactId);
    report(toolbar);
    return () => report(undefined);
  }, [artifactId, sink, toolbar]);
  return null;
}

/** The version control the view row draws (`view-row-tools.tsx`) for the slot's props. */
function RowTools(props: SlotProps): ReactNode {
  return useViewRowTools(props).toolbar ?? null;
}

/** The row's version control at the address the router holds, the route read from it at every
 *  render, as the page's root reads it. */
function AddressedTools({ issue }: { issue: IssueDetails }): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return <RowTools issue={issue} route={route} />;
}

/** Where the router is, the outline its state hands an opened document, and which documents
 *  draw their changes against the current text: the page's toolbars' `diffs`, from which the
 *  stage draws an opened document's change view (`stage-landing.tsx`'s `showDiff`). */
function Where(): ReactNode {
  const { key, pathname, search, state } = useLocation();
  const { diffs } = useDocumentToolbars();
  const outline =
    typeof state === "object" && state !== null && "outline" in state ? String(state.outline) : "";
  return (
    <output
      data-diffs={[...diffs].join(" ")}
      data-key={key}
      data-outline={outline}
      data-testid="where"
    >
      {`${pathname}${search}`}
    </output>
  );
}

/** The view row's version control at `address`, under the page's toolbars and inside
 *  `NoTooltips`, as the page draws it, with `editor` open beside it where one is given. */
function drawRowTools(
  address: string,
  editor?: { artifactId: string; toolbar: DocumentToolbar }
): RenderResult {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={client}>
        <NoTooltips>
          <DocumentToolbarsProvider>
            {editor === undefined ? null : <OpenEditor {...editor} />}
            <AddressedTools issue={ISSUE} />
            <Where />
          </DocumentToolbarsProvider>
        </NoTooltips>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// R3: the control reads a document only where the page shows one, the view's or the opened
// one's. The outline, the Decisions view, which has no document of its role, and Documents' list
// draw none, even with an editor of the spec open in the outline.
test("with no view on and no document open the version control is not drawn", async () => {
  for (const address of [
    "/issues/CORE-1/conversation",
    "/issues/CORE-1/decisions",
    "/issues/CORE-1/artifacts",
  ]) {
    const view = drawRowTools(address, {
      artifactId: SPEC.id,
      toolbar: editorToolbar([version(1)]),
    });
    try {
      await screen.findByTestId("where");
      expect(screen.queryByTestId("issue-version-control"), address).toBeNull();
      expect(screen.queryByRole("button", { name: pickNamed("Version") }), address).toBeNull();
    } finally {
      view.unmount();
    }
  }
  // The same row under the Spec view draws it.
  const view = drawRowTools("/issues/CORE-1/spec");
  try {
    expect(await screen.findByTestId("issue-version-control")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

// R3: under a view the versions are those of that view's document on today's model, and with a
// document open the document's; where the document's editor is on the page they are the ones it
// read, which a version just named makes newer than the issue's own read.
test("under the Spec view it lists the spec's versions, and under a document the document's", async () => {
  const user = userEvent.setup();
  const notesEditor = {
    artifactId: NOTES.id,
    toolbar: editorToolbar([
      version(3, "Named in the editor"),
      version(2),
      version(1, "First notes"),
    ]),
  };
  // Each list as its rows read, the tick of the picked one first: the document as it stands,
  // since no address below pins a version.
  const current = "✓Current version";
  const cases: readonly [string, typeof notesEditor | undefined, readonly string[]][] = [
    ["/issues/CORE-1/spec", undefined, [current, listed(2, "Settled the scope"), listed(1)]],
    ["/issues/CORE-1/verification", undefined, [current, listed(1)]],
    [
      "/issues/CORE-1/plan",
      undefined,
      [current, listed(3, "Split the work"), listed(2), listed(1)],
    ],
    [
      "/issues/CORE-1/artifacts/notes-md",
      undefined,
      [current, listed(2), listed(1, "First notes")],
    ],
    [
      "/issues/CORE-1/artifacts/spec",
      undefined,
      [current, listed(2, "Settled the scope"), listed(1)],
    ],
    [
      "/issues/CORE-1/artifacts/notes-md",
      notesEditor,
      [current, listed(3, "Named in the editor"), listed(2), listed(1, "First notes")],
    ],
  ];
  for (const [address, editor, options] of cases) {
    const view = drawRowTools(address, editor);
    try {
      await screen.findByTestId("issue-version-control");
      const list = await openList(user, "Version");
      await waitFor(() =>
        expect(rows(list), `${address} with ${editor === undefined ? "no" : "its"} editor`).toEqual(
          [...options]
        )
      );
    } finally {
      view.unmount();
    }
  }
});

// R3: the picker's text box narrows the versions by what each row says of its version: its
// number, the name its writer gave it, and the day it was made. Here the editor's versions, whose
// numbers, names and days share no word, so each word typed leaves one version; words no version
// holds leave none, and the list says so.
test("the picker narrows the versions by number, by name and by date", async () => {
  const user = userEvent.setup();
  const dated = (number: number, created_at: string, summary: string | null = null): Version => ({
    authors: [{ id: "alice", kind: "user" }],
    created_at,
    named: summary !== null,
    number,
    summary,
  });
  const versions = [
    dated(12, "2026-03-05T12:00:00Z", "Settled the scope"),
    dated(7, "2026-02-14T12:00:00Z"),
    dated(3, "2026-01-20T12:00:00Z", "First draft"),
  ];
  const [twelve = "", seven = "", three = ""] = versions.map((one) => shortDay(one.created_at));
  const view = drawRowTools("/issues/CORE-1/artifacts/notes-md", {
    artifactId: NOTES.id,
    toolbar: editorToolbar(versions),
  });
  try {
    const control = await screen.findByTestId("issue-version-control");
    await within(control).findByRole("status", { name: "connected" });
    const list = await openList(user, "Version");
    expect(rows(list)).toEqual([
      "✓Current version",
      `Version 12 — Settled the scope · ${twelve}`,
      `Version 7 · ${seven}`,
      `Version 3 — First draft · ${three}`,
    ]);
    const search = screen.getByRole("combobox", { name: "Search versions" });
    for (const [words, left] of [
      ["12", `Version 12 — Settled the scope · ${twelve}`],
      ["draft", `Version 3 — First draft · ${three}`],
      [seven, `Version 7 · ${seven}`],
    ] as const) {
      await user.clear(search);
      await user.type(search, words);
      expect(rows(list), `"${words}" typed`).toEqual([left]);
    }
    await user.clear(search);
    await user.type(search, "no such words");
    expect(within(list).queryAllByRole("option")).toEqual([]);
    expect(within(list).getByText("No version matches these words.")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

// R3: a version picked opens that version: under a view its own address pins it (`?v=`), and
// with a document open the document's address does, and the control then reads that version and
// offers its comparison. A pick of the version shown moves nowhere, as a `<select>` set to the
// value it holds fires nothing, and "Current version" takes the pin out.
test("a pick opens that version and the address keeps it", async () => {
  const user = userEvent.setup();
  for (const [address, row] of [
    ["/issues/CORE-1/spec", listed(1)],
    ["/issues/CORE-1/artifacts/notes-md", listed(1, "First notes")],
  ] as const) {
    const view = drawRowTools(address);
    try {
      await screen.findByTestId("issue-version-control");
      const where = screen.getByTestId("where");
      await pick(user, "Version", row);
      await waitFor(() => expect(where.textContent, address).toBe(`${address}?v=1`));
      const control = screen.getByTestId("issue-version-control");
      expect(
        within(control).getByRole("button", { name: `Version ${row}` }),
        address
      ).toHaveFocus();
      expect(
        within(control).getByRole("button", { name: "Diff vs current" }),
        address
      ).toBeInTheDocument();

      const at = where.getAttribute("data-key");
      await pick(user, "Version", row);
      expect(where.textContent, address).toBe(`${address}?v=1`);
      expect(where.getAttribute("data-key"), `${address}: the version shown moved`).toBe(at);

      await pick(user, "Version", "Current version");
      await waitFor(() => expect(where.textContent, address).toBe(address));
      expect(
        within(screen.getByTestId("issue-version-control")).queryByRole("button", {
          name: "Diff vs current",
        }),
        address
      ).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

// R3: a version the address pins (`?v=<n>`) is the one the control reads, under a view and with
// a document open: its trigger shows that version and its list opens on it, and the address is
// left as it was.
test("`?v=<n>` opens that version under a view and in a document, and the address keeps it", async () => {
  const user = userEvent.setup();
  for (const [address, row] of [
    ["/issues/CORE-1/spec?v=2", listed(2, "Settled the scope")],
    ["/issues/CORE-1/artifacts/notes-md?v=1", listed(1, "First notes")],
  ] as const) {
    const view = drawRowTools(address);
    try {
      const control = await screen.findByTestId("issue-version-control");
      expect(
        within(control).getByRole("button", { name: `Version ${row}` }),
        address
      ).toBeInTheDocument();
      const list = await openList(user, "Version");
      expect(
        rows(list).filter((one) => one.startsWith("✓")),
        address
      ).toEqual([`✓${row}`]);
      expect(screen.getByTestId("where").textContent, address).toBe(address);
    } finally {
      view.unmount();
    }
  }
});

// R3: the control names a version, and says so: "Name version" opens the name dialog where no
// editor of the document is on the page, and asks the editor to name one where it is. No
// control of it, nor of the dialog, reads "Name" alone.
test("Name version names a version, and no control reads Name alone", async () => {
  const user = userEvent.setup();
  const alone = drawRowTools("/issues/CORE-1/spec");
  try {
    const control = await screen.findByTestId("issue-version-control");
    await user.click(within(control).getByRole("button", { name: "Name version" }));
    const dialog = await screen.findByRole("dialog", { name: "Name this version" });
    expect(within(dialog).getByLabelText("What changed?")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Name" })).toBeNull();
  } finally {
    alone.unmount();
  }

  const toolbar = editorToolbar([version(1)]);
  const requestNamedVersion = spyOn(toolbar, "requestNamedVersion");
  const beside = drawRowTools("/issues/CORE-1/artifacts/notes-md", {
    artifactId: NOTES.id,
    toolbar,
  });
  try {
    const control = await screen.findByTestId("issue-version-control");
    await waitFor(() => expect(within(control).getByRole("status")).toBeInTheDocument());
    await user.click(within(control).getByRole("button", { name: "Name version" }));
    expect(requestNamedVersion).toHaveBeenCalledTimes(1);
    // The editor's own dialog names it, so the control opens none of its own.
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByRole("button", { name: "Name" })).toBeNull();
  } finally {
    beside.unmount();
  }
});

// R3: a pinned version is compared with the document's current text. With the document open,
// the comparison turns on that document's change view, which the stage draws it with
// (`showDiff`), and the control then goes back to the version itself. Under a view there is no
// text of the document to draw it over, so the comparison opens the document at the pinned
// version with its change view on. With no version pinned there is nothing to compare.
test("Compare shows the change view against the current text", async () => {
  const user = userEvent.setup();
  const opened = drawRowTools("/issues/CORE-1/artifacts/notes-md?v=1", {
    artifactId: NOTES.id,
    toolbar: editorToolbar([version(2), version(1, "First notes")]),
  });
  try {
    const control = await screen.findByTestId("issue-version-control");
    const where = screen.getByTestId("where");
    expect(where).toHaveAttribute("data-diffs", "");
    await user.click(within(control).getByRole("button", { name: "Diff vs current" }));
    expect(where).toHaveAttribute("data-diffs", NOTES.id);
    expect(where).toHaveTextContent("/issues/CORE-1/artifacts/notes-md?v=1");
    await user.click(within(control).getByRole("button", { name: "Show version" }));
    expect(where).toHaveAttribute("data-diffs", "");
  } finally {
    opened.unmount();
  }

  const underView = drawRowTools("/issues/CORE-1/spec?v=1");
  try {
    const control = await screen.findByTestId("issue-version-control");
    await user.click(within(control).getByRole("button", { name: "Diff vs current" }));
    const where = screen.getByTestId("where");
    await waitFor(() => expect(where).toHaveTextContent("/issues/CORE-1/artifacts/spec?v=1"));
    expect(where).toHaveAttribute("data-diffs", SPEC.id);
    // The spec opened at that version, its change view on, goes back through Documents' list to
    // the view it was opened from, at its own address, the version and all (part N's R2).
    expect(where).toHaveAttribute("data-outline", "/issues/CORE-1/spec?v=1");
    expect(
      within(screen.getByTestId("issue-version-control")).getByRole("button", {
        name: "Show version",
      })
    ).toBeInTheDocument();
  } finally {
    underView.unmount();
  }

  const current = drawRowTools("/issues/CORE-1/spec");
  try {
    const control = await screen.findByTestId("issue-version-control");
    expect(within(control).queryByRole("button", { name: "Diff vs current" })).toBeNull();
  } finally {
    current.unmount();
  }
});

// R3: the control copies a link to the document, at the version it reads, and says whether the
// copy succeeded: "Copied", or, where neither clipboard path takes it, the link to select by
// hand.
test("Copy link says the link was copied, or that the copy failed", async () => {
  const user = userEvent.setup();
  const clipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  const execCommand = Object.getOwnPropertyDescriptor(document, "execCommand");
  const writeText = spyOn({ writeText: async (_text: string) => undefined }, "writeText");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const view = drawRowTools("/issues/CORE-1/spec?v=2");
  try {
    const control = await screen.findByTestId("issue-version-control");
    const copy = within(control).getByRole("button", { name: /^Copy reference / });
    await user.click(copy);
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1));
    const link = writeText.mock.calls[0]?.[0] ?? "";
    expect(link).toMatch(/^dispatch:\/\/CORE-1\b.*2/);
    expect(await within(control).findByText("Copied", { exact: true })).toBeInTheDocument();

    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    Object.defineProperty(document, "execCommand", { configurable: true, value: () => false });
    await user.click(copy);
    const failed = await within(control).findByText(/^Copy failed -/);
    expect(failed).toHaveTextContent(`Copy failed - ${link}`);
    expect(within(control).queryByText("Copied", { exact: true })).toBeNull();
  } finally {
    view.unmount();
    if (clipboard === undefined) Reflect.deleteProperty(navigator, "clipboard");
    else Object.defineProperty(navigator, "clipboard", clipboard);
    if (execCommand === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", execCommand);
  }
});

// R3: the live connection and the link to the block the caret is in are an editor's, so they
// stand beside the editor of the document the control reads, read through the page's toolbars,
// and nowhere else: not with no editor on the page, and not beside another document's editor.
test("the connection dot and the caret's block link stand only beside an open editor", async () => {
  const cases: readonly [string, string | undefined, boolean][] = [
    ["/issues/CORE-1/spec", undefined, false],
    ["/issues/CORE-1/artifacts/notes-md", undefined, false],
    ["/issues/CORE-1/artifacts/notes-md", SPEC.id, false],
    ["/issues/CORE-1/artifacts/notes-md", NOTES.id, true],
    ["/issues/CORE-1/spec", SPEC.id, true],
  ];
  for (const [address, editorOf, beside] of cases) {
    const what = `${address} with ${editorOf ?? "no"} editor`;
    const view = drawRowTools(
      address,
      editorOf === undefined
        ? undefined
        : { artifactId: editorOf, toolbar: editorToolbar([version(1)]) }
    );
    try {
      const control = await screen.findByTestId("issue-version-control");
      if (beside) {
        expect(
          await within(control).findByRole("status", { name: "connected" }),
          what
        ).toBeVisible();
        expect(
          within(control).getByRole("button", { name: "Copy link to block" }),
          what
        ).toBeVisible();
      } else {
        expect(within(control).queryByRole("status"), what).toBeNull();
        expect(
          within(control).queryByRole("button", { name: "Copy link to block" }),
          what
        ).toBeNull();
        // What it draws instead is the issue's own read of the document's versions.
        expect(within(control).getByRole("button", { name: "Name version" }), what).toBeVisible();
      }
    } finally {
      view.unmount();
    }
  }
});

// R3, R31: the approval entries stay in the identity block. The spec waits on an approval, and
// the control draws none of it under the Spec view, with the spec open, or beside its editor.
test("no approval control is drawn", async () => {
  for (const [address, editor] of [
    ["/issues/CORE-1/spec", false],
    ["/issues/CORE-1/spec?v=2", false],
    ["/issues/CORE-1/artifacts/spec", true],
  ] as const) {
    const view = drawRowTools(
      address,
      editor ? { artifactId: SPEC.id, toolbar: editorToolbar([version(2), version(1)]) } : undefined
    );
    try {
      const control = await screen.findByTestId("issue-version-control");
      if (editor) await within(control).findByRole("status");
      expect(within(control).queryByRole("button", { name: /approv/i }), address).toBeNull();
      expect(control.textContent ?? "", address).not.toMatch(/approv/i);
    } finally {
      view.unmount();
    }
  }
});
/** Sets happy-dom's window `width` px wide, which its `matchMedia` answers from, and answers the
 *  function that puts the width back. */
function windowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width });
  return () => window_.happyDOM.setViewport({ width: was });
}

// At phone width, pressing Name version in the Outline sheet when an editor is on the page closes
// the sheet before asking the editor for its naming dialog, so the dialog opens over the page and
// takes the focus rather than opening under the sheet. With no editor on the page, the version
// control's own NameVersion dialog still opens inside the sheet.
test("in the Outline sheet at a phone width, Name version closes the sheet before calling the editor's requestNamedVersion", async () => {
  const restoreWidth = windowWidth(PHONE_WIDTH);
  const restoreReads = stubReads();
  try {
    const user = userEvent.setup();
    const route = { key: ISSUE.key, kind: "spec" } as const;
    const atRequest: { active: Element | null; open: boolean | undefined } = {
      active: null,
      open: undefined,
    };
    const toolbar = editorToolbar([version(1)]);
    const requestNamedVersion = spyOn(toolbar, "requestNamedVersion").mockImplementation(() => {
      atRequest.open = screen.queryByTestId("issue-outline-sheet") !== null;
      atRequest.active = document.activeElement;
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const withEditor = render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/spec`]}>
        <AppProviders client={client}>
          <ProvidersSlot issue={ISSUE} route={route}>
            <NoTooltips>
              <OutlineSheet
                slot={{ issue: ISSUE, route }}
                tools={
                  <VersionControl
                    artifact={SPEC}
                    isClosed={false}
                    onShowDiffChange={() => {}}
                    onVersionChange={() => {}}
                    showDiff={false}
                    toolbar={toolbar}
                    version={undefined}
                  />
                }
              />
            </NoTooltips>
          </ProvidersSlot>
        </AppProviders>
      </MemoryRouter>
    );
    try {
      const outlineButton = screen.getByRole("button", { name: CONTROL_LABELS.outline });
      await user.click(outlineButton);
      const sheet = await screen.findByTestId("issue-outline-sheet");
      await user.click(within(sheet).getByRole("button", { name: CONTROL_LABELS.name_version }));
      await waitFor(() => expect(requestNamedVersion).toHaveBeenCalledTimes(1));
      expect(
        screen.queryByTestId("issue-outline-sheet"),
        "the Outline sheet is still open"
      ).toBeNull();
      expect(atRequest.open, "requestNamedVersion ran while the Outline sheet was still open").toBe(
        false
      );
      expect(
        atRequest.active,
        "the Outline sheet had not returned focus to its opener before requestNamedVersion ran"
      ).toBe(outlineButton);
    } finally {
      withEditor.unmount();
    }

    // With no editor on the page, Name version still opens its own dialog inside the sheet.
    const withoutEditor = render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/spec`]}>
        <AppProviders client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <ProvidersSlot issue={ISSUE} route={route}>
            <NoTooltips>
              <OutlineSheet
                slot={{ issue: ISSUE, route }}
                tools={
                  <VersionControl
                    artifact={SPEC}
                    isClosed={false}
                    onShowDiffChange={() => {}}
                    onVersionChange={() => {}}
                    showDiff={false}
                    toolbar={undefined}
                    version={undefined}
                  />
                }
              />
            </NoTooltips>
          </ProvidersSlot>
        </AppProviders>
      </MemoryRouter>
    );
    try {
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.outline }));
      const sheet = await screen.findByTestId("issue-outline-sheet");
      await user.click(within(sheet).getByRole("button", { name: CONTROL_LABELS.name_version }));
      expect(
        await screen.findByRole("dialog", { name: "Name this version" }),
        "NameVersion's own dialog did not open"
      ).toBeInTheDocument();
      expect(
        screen.queryByTestId("issue-outline-sheet"),
        "the Outline sheet closed for NameVersion's own dialog"
      ).not.toBeNull();
    } finally {
      withoutEditor.unmount();
    }
  } finally {
    for (const read of restoreReads) read.mockRestore();
    restoreWidth();
  }
});
