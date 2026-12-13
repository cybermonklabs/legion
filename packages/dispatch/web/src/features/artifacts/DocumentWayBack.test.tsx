import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, useLocation } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { details } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { Artifact, IssueDetails } from "../../api/types";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { ArtifactHeader } from "./ArtifactHeader";
import { DeletedDocument } from "./DeletedDocument";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function document(overrides: Partial<Artifact> = {}): Artifact {
  return {
    created_at: "2026-11-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc",
    name: "Lauch notes",
    primary: false,
    project: "CORE",
    ref_key: "CORE-1/lauch-notes",
    session_id: null,
    slug: "lauch-notes",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-11-10T00:00:00Z",
        named: false,
        number: 1,
        summary: null,
      },
    ],
    ...overrides,
  };
}

function toolbar(): DocumentToolbar {
  return {
    connection: "connected",
    copyBlockLink: () => Promise.resolve(true),
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versions: [],
  };
}

test("Name version says it is busy while the version is named", () => {
  const artifact = document({ primary: true });
  const header = (isNamingVersion: boolean) => (
    <MemoryRouter>
      <ArtifactHeader
        artifact={artifact}
        highlight={false}
        showVersionPicker={false}
        toolbar={{ ...toolbar(), isNamingVersion }}
        version={undefined}
      >
        {null}
      </ArtifactHeader>
    </MemoryRouter>
  );
  const view = render(header(false));
  try {
    const opener = screen.getByRole("button", { name: "Name version" });
    view.rerender(header(true));
    expect(opener.textContent).toBe("Naming…");
    expect(opener).toHaveAccessibleName("Naming…");
    expect(opener).toHaveAttribute("aria-disabled", "true");
  } finally {
    view.unmount();
  }
});

function Location(): ReactNode {
  const { pathname, search } = useLocation();
  return <output data-testid="location">{`${pathname}${search}`}</output>;
}

/** The address of `artifact`'s own page on its issue. */
function pathOf(artifact: Artifact): string {
  return buildIssuePath({ key: "CORE-1", kind: "artifact", slug: artifact.slug });
}

/**
 * The document's own page, cut to the header and a link to each of the issue's documents: as on
 * the issue's page, the header draws the document the route names, and one header is drawn for
 * one document after another as the route moves. The artifact comes from the issue's document
 * list read, which is the read the two controls mark stale, so a correction that lands shows its
 * new title here without the page being loaded again.
 */
function Page({ isClosed }: { readonly isClosed: boolean }): ReactNode {
  const { pathname } = useLocation();
  const route = parseIssuePath(pathname);
  const read = useQuery({
    queryKey: ["artifacts", "CORE-1"],
    queryFn: () => api.listArtifacts("CORE-1"),
  });
  const artifact =
    route?.kind === "artifact" ? read.data?.find(({ slug }) => slug === route.slug) : undefined;
  return (
    <>
      <nav>
        {read.data?.map((each) => (
          <Link key={each.id} to={pathOf(each)}>
            {each.name}
          </Link>
        ))}
      </nav>
      {artifact === undefined ? null : (
        <ArtifactHeader
          artifact={artifact}
          highlight={false}
          isClosed={isClosed}
          showVersionPicker={false}
          toolbar={toolbar()}
          version={undefined}
        >
          {null}
        </ArtifactHeader>
      )}
    </>
  );
}

/** Renders that page at `path` inside the app's main element, which takes a focus (`app.tsx`),
 *  with a document list of one that the writes below move, and hands back its query client,
 *  which a case that stops a late write reaches as the shell's indicator does. */
function renderPage(path: string, isClosed = false) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <main id="main-content" tabIndex={-1}>
          <Page isClosed={isClosed} />
        </main>
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, queryClient };
}

const documentPath = buildIssuePath({ key: "CORE-1", kind: "artifact", slug: "lauch-notes" });

// The correction writes the name alone and the slug does not move, so the person stays on the
// address they were on and the title they corrected is the one the page shows them.
test("the correction sends the rename and shows the new title with no reload", async () => {
  const user = userEvent.setup();
  let stored = document();
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve([stored])
  );
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input) => {
    stored = { ...stored, name: input.name };
    return Promise.resolve(stored);
  });
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    const title = screen.getByRole("textbox", { name: "Title" });
    expect(title).toHaveValue("Lauch notes");
    await saveTitle(user, "Launch notes");

    await waitFor(() =>
      expect(renameArtifact).toHaveBeenCalledWith(
        "artifact-1",
        { name: "Launch notes" },
        keyedAttempt
      )
    );
    // The list read moved on its own, so the header and the issue's document list both show the
    // corrected title, and the address did not change.
    expect(await screen.findByRole("heading", { name: "Launch notes" })).not.toBeNull();
    expect(screen.getByTestId("location").textContent).toBe(documentPath);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
  }
});

/** Types `title` over the open correction's field and saves it. */
async function saveTitle(user: UserEvent, title: string): Promise<void> {
  const field = screen.getByRole("textbox", { name: "Title" });
  await user.clear(field);
  await user.click(field);
  await user.paste(title);
  await user.click(screen.getByRole("button", { name: "Save" }));
}

/**
 * Dispatch's answers, held until the case gives them: a mocked write returns `answer(reply)`,
 * whose `reply` returns the answer or throws the refusal, and `give()` gives every answer held
 * since its last call inside `act`, once the press that sent it is out, as docs/testing.md
 * ("The act rule of a Dispatch unit test") says. On the held clock a press's own wait ends a
 * few turns after its last event, so an answer given at once lands after that wait and updates
 * the page outside `act`.
 */
function heldAnswers() {
  let held = Promise.withResolvers<void>();
  return {
    answer<T>(reply: () => T): Promise<T> {
      return held.promise.then(reply);
    },
    async give(): Promise<void> {
      const given = held;
      held = Promise.withResolvers<void>();
      await act(async () => {
        given.resolve();
      });
    },
  };
}

// A correction the reader stopped belongs to the press that made it, never to the title it
// carried. Here the stopped correction to "Launch notes" had reached Dispatch, a correction to
// "Launch plan" landed after it, and the person corrects the title back to "Launch notes". Sent
// under the stopped press's key, that press would be answered with what the stopped one did -
// Dispatch makes no request twice under one key - and the title would stay "Launch plan" with
// the form closed as if it were saved. So it goes under a key of its own, and the title ends as
// the person last wrote it.
test("correcting the title back to one a stopped correction carried goes under its own key and lands", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let stored = document();
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve([stored])
  );
  // Dispatch as it keeps a key (`api/request_keys.go`): the first request under a key makes the
  // correction, and each later one under it is answered with that answer, nothing made again.
  // While the line is down no answer comes back, though the correction was made; once it is up,
  // each answer is held for the case to give (`heldAnswers`).
  const answers = new Map<string, Artifact>();
  const held = heldAnswers();
  let answering = false;
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input, bounds) => {
    const key = bounds?.key ?? "";
    let answer = answers.get(key);
    if (answer === undefined) {
      stored = { ...stored, name: input.name };
      answer = stored;
      answers.set(key, answer);
    }
    return answering
      ? held.answer(() => answer)
      : Promise.reject(
          new NetworkError("/api/v1/artifacts/artifact-1", new TypeError("Failed to fetch"))
        );
  });
  const view = renderPage(documentPath);
  view.queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    await saveTitle(user, "Launch notes");
    await stopTheLateWrite(view.queryClient);
    const stoppedKey = renameArtifact.mock.calls[0]?.[2]?.key;

    answering = true;
    await saveTitle(user, "Launch plan");
    await held.give();
    expect(await screen.findByRole("heading", { name: "Launch plan" })).not.toBeNull();

    await user.click(screen.getByRole("button", { name: "Correct title" }));
    await saveTitle(user, "Launch notes");
    await held.give();
    await tick(1_000);

    const back = renameArtifact.mock.calls.at(-1);
    expect(back?.[1]).toEqual({ name: "Launch notes" });
    expect(back?.[2]?.key).not.toBe(stoppedKey);
    expect(stored.name).toBe("Launch notes");
    expect(await screen.findByRole("heading", { name: "Launch notes" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
    realClock();
  }
});

// The heading of a page whose correction the reader stopped still shows the title the page read
// before the press, which may no longer be the title: here the correction had reached Dispatch.
// So the page reads the document again, and the heading shows the title Dispatch holds, which is
// what the form's sentence sends the reader to read before pressing Save again.
test("a stopped correction reads the document again, so the heading shows the title Dispatch holds", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let stored = document();
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve([stored])
  );
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input) => {
    stored = { ...stored, name: input.name };
    return Promise.reject(
      new NetworkError("/api/v1/artifacts/artifact-1", new TypeError("Failed to fetch"))
    );
  });
  const view = renderPage(documentPath);
  view.queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    await saveTitle(user, "Launch notes");
    await stopTheLateWrite(view.queryClient);

    expect(stored.name).toBe("Launch notes");
    expect(screen.getByRole("heading", { name: "Launch notes" })).not.toBeNull();
    const said = screen
      .getByRole("form", { name: "Correct title" })
      .querySelector('[role="alert"]');
    expect(said?.textContent).toBe(
      "Dispatch has not confirmed the title “Launch notes”: it may have been saved. The heading " +
        "reads the title again from Dispatch: where it does not show this one, Save sends it " +
        "again as a new correction."
    );
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
    realClock();
  }
});

// Every name rule is the server's, so its refusal is shown as the sentence it came as.
test("a refused correction shows the server's own sentence", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const renameArtifact = spyOn(api, "renameArtifact").mockRejectedValue(
    new ApiError(409, {
      code: "ARTIFACT_NAME_TAKEN",
      error: "CORE-1 already holds a document named Launch notes",
    })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    await saveTitle(user, "Launch notes");

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "CORE-1 already holds a document named Launch notes"
    );
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
  }
});

// INFRA-3135. The focus follows the form: Correct title opens it with the focus in Title, and
// Cancel closes it with the focus back on Correct title. By the keyboard the same: Enter on the
// button opens it, and Enter in Title with the title as it stands closes it, the focus again on
// the button that opened it rather than dropped on the page.
test("Correct title puts the focus in Title, and closing the form gives it back to the button", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("button", { name: "Correct title" })).toHaveFocus();

    await user.keyboard("{Enter}");
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("button", { name: "Correct title" })).toHaveFocus();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
  }
});

// Safari focuses no button a pointer press lands on: its press focuses the first element above the
// button that takes a focus, the page's main element here, as on every page of Dispatch. A press
// of Cancel so takes the focus out of the form before the form closes, and the form still gives
// it back to Correct title as it closes: the press put it there. The press here is a click whose
// `mousedown` default, the move of the focus to Cancel, is prevented, and whose `mousedown`
// focuses the main element, as WebKit's walk does.
test("a pointer press of Cancel that puts the focus on the page's main element, as Safari's does, gives it back to Correct title", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();
    const main = screen.getByRole("main");
    const cancel = screen.getByRole("button", { name: "Cancel" });
    const focusAtClick: (Element | null)[] = [];
    cancel.addEventListener(
      "mousedown",
      (event) => {
        event.preventDefault();
        main.focus();
      },
      { once: true }
    );
    cancel.addEventListener("click", () => focusAtClick.push(window.document.activeElement), {
      capture: true,
      once: true,
    });
    await user.click(cancel);
    expect(focusAtClick).toEqual([main]);
    expect(screen.queryByRole("form", { name: "Correct title" })).toBeNull();
    expect(screen.getByRole("button", { name: "Correct title" })).toHaveFocus();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
  }
});

/** Presses the page's Delete, then the Delete of the dialog it opens, as a person deletes the
 *  document the page shows; answers the dialog, which stays open while the delete is out and
 *  where Dispatch refuses it. */
async function deleteThrough(user: UserEvent): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: "Delete" }));
  const dialog = screen.getByRole("dialog", { name: /^Delete / });
  await user.click(within(dialog).getByRole("button", { name: "Delete" }));
  return dialog;
}

// The delete asks first, in one dialog that names the document and says what stays, and Cancel
// there sends nothing. Once it lands, the person stays on the document's own address, which its
// owner's read no longer holds, so the page draws the deleted page there. A version route is
// normalised away: no version of a deleted document is read.
test("the delete asks first, sends the delete and leaves the person on the document's address", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [document()];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
    stored = [];
    return Promise.resolve();
  });
  const view = renderPage(`${documentPath}?v=1`);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const asked = screen.getByRole("dialog", { name: "Delete Lauch notes?" });
    expect(asked).toHaveTextContent(
      "Delete Lauch notes?Comments, asks and links on it stay, and Restore brings it back."
    );
    await user.click(within(asked).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(deleteArtifact).not.toHaveBeenCalled();
    await deleteThrough(user);

    await waitFor(() => expect(deleteArtifact).toHaveBeenCalledWith("artifact-1", keyedAttempt));
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe(documentPath));
    // The list read moved, and it no longer holds the document.
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Lauch notes" })).toBeNull());
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

// The removal of a document (`RemoveDocument`) is pressed through the header's Delete and the
// Delete of the dialog it opens, by the keyboard here. The dialog's Delete is held while the
// delete and the issue read after it are out, so it keeps the reader's focus. That read takes
// the header away, the dialog and both Deletes with it, and the focus goes on to the control
// still drawn before them rather than to the page's body.
test("Remove hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const write = Promise.withResolvers<void>();
  const read = Promise.withResolvers<IssueDetails>();
  const current: IssueDetails = {
    ...details,
    artifacts: [document()],
  };
  const getIssue = spyOn(api, "getIssue")
    .mockResolvedValueOnce(current)
    .mockReturnValue(read.promise);
  const remove = spyOn(api, "deleteArtifact").mockReturnValue(write.promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const stopFixup = emulateChromiumFocusFixup();
  function IssueDocument(): ReactNode {
    const issue = useQuery({
      queryKey: ["issue", "CORE-1"],
      queryFn: () => api.getIssue("CORE-1"),
    });
    const artifact = issue.data?.artifacts?.[0];
    return artifact === undefined ? null : (
      <ArtifactHeader
        artifact={artifact}
        highlight={false}
        showVersionPicker={false}
        toolbar={toolbar()}
        version={undefined}
      >
        {null}
      </ArtifactHeader>
    );
  }
  const view = render(
    <MemoryRouter initialEntries={[documentPath]}>
      <QueryClientProvider client={client}>
        {/* Today's issue page draws the header within the shell's main. */}
        <main>
          <Link to={buildIssuePath({ key: "CORE-1", kind: "issue" })}>Overview</Link>
          <IssueDocument />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const opener = await screen.findByRole("button", { name: "Delete" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Delete Lauch notes?" });
    const pressed = within(dialog).getByRole("button", { name: "Delete" });
    // The dialog's Delete takes the focus a frame after the dialog opens (`useDialog`).
    await afterFrameAndTasks();
    expect(pressed).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(remove).toHaveBeenCalledTimes(1));
    await act(async () => write.resolve());
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(
      pressed,
      "the dialog's held Delete kept the focus while the issue read was out"
    ).toHaveFocus();
    await act(async () => read.resolve({ ...current, artifacts: [] }));
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    expect(opener).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(globalThis.document.activeElement).toBe(screen.getByRole("link", { name: "Overview" }));
  } finally {
    stopFixup();
    view.unmount();
    client.clear();
    getIssue.mockRestore();
    remove.mockRestore();
  }
});

// Dispatch refuses the delete of the primary document and of a role document
// (`409 ARTIFACT_NOT_DELETABLE`), and a document deleted meanwhile answers as the first delete
// did; either way its sentence is shown in the dialog, where the person pressed, and the
// document stays.
test("a refused delete shows the server's own sentence in the dialog and the document stays", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const refusal = "artifact lauch-notes (Lauch notes) is not deletable: it plays the plan role";
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new ApiError(409, { code: "ARTIFACT_NOT_DELETABLE", error: refusal })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const dialog = await deleteThrough(user);

    expect(await within(dialog).findByRole("alert")).toHaveTextContent(refusal);
    expect(screen.getByRole("dialog", { name: "Delete Lauch notes?" })).toBe(dialog);
    expect(screen.getByRole("heading", { name: "Lauch notes" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

// A `410 ARTIFACT_DELETED` is Dispatch's own refusal of a write to a document already deleted,
// whatever route answers it; the dialog shows its words as it shows any refusal's.
test("a delete refused as deleted shows the server's words in the dialog", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const refusal =
    "artifact lauch-notes (Lauch notes) was deleted by user bob at 2026-11-30T10:00:00Z; dispatch artifact-restore brings it back";
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new ApiError(410, { code: "ARTIFACT_DELETED", error: refusal })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const dialog = await deleteThrough(user);

    expect(await within(dialog).findByRole("alert")).toHaveTextContent(refusal);
    expect(screen.getByRole("heading", { name: "Lauch notes" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

// While the delete is out the dialog stays open, its Delete held, `aria-disabled` and never
// `disabled`, so it keeps the focus, and a second press sends nothing; the dialog closes once the
// delete has landed and the list has been read again.
test("while the delete is out, the dialog stays open and its Delete is held", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [document()];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(async () => {
    await landed;
    stored = [];
  });
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const dialog = await deleteThrough(user);
    await waitFor(() => expect(deleteArtifact).toHaveBeenCalledTimes(1));
    const held = within(dialog).getByRole("button", { name: "Deleting…" });
    expect(held).toHaveAttribute("aria-disabled", "true");
    expect(held).not.toBeDisabled();
    await user.click(held);
    expect(deleteArtifact).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("dialog", { name: "Delete Lauch notes?" })).toBe(dialog);

    await act(async () => land());
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByRole("heading", { name: "Lauch notes" })).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

// A delete is a `DELETE`, which sends no key, and Dispatch keeps no answer for one. Here the
// reader stopped a delete that had reached Dispatch while the line was down, while a release
// rolled and an earlier build's removal answered it: the document is gone, and no answer came
// back. Pressed while its refusal is on screen, the dialog's Delete is the Retry of that delete
// (`retry`), a new `DELETE` to Dispatch, which finds no document and answers
// `404 ARTIFACT_NOT_FOUND`. That is the delete done - the document is gone, which is what the
// person asked - so the page shows the document gone and no refusal.
test("Delete after a stopped delete that landed takes the not-found as done", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let stored: Artifact[] = [document()];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  // Dispatch as it answers a `DELETE`, whatever key the page hands the call: one that finds the
  // document removes it, and one after it finds none. While the line is down no answer comes
  // back, though the first removal reached Dispatch and was made; once it is up, each answer is
  // held for the case to give (`heldAnswers`).
  const held = heldAnswers();
  let answering = false;
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
    if (!answering) {
      stored = [];
      return Promise.reject(
        new NetworkError("/api/v1/artifacts/artifact-1", new TypeError("Failed to fetch"))
      );
    }
    if (stored.length === 0) {
      return held.answer(() => {
        throw new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" });
      });
    }
    stored = [];
    return held.answer(() => undefined);
  });
  const view = renderPage(documentPath);
  view.queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await deleteThrough(user);
    await stopTheLateWrite(view.queryClient);
    expect(screen.getByRole("alert")).not.toBeNull();
    // The key each call is handed is the one the page holds that press under, which a `DELETE`
    // does not send: what it tells here is that Remove made the stopped press again.
    const stoppedKey = deleteArtifact.mock.calls[0]?.[1]?.key;
    const stopped = deleteArtifact.mock.calls.length;

    answering = true;
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
    await held.give();
    await tick(1_000);

    expect(deleteArtifact).toHaveBeenCalledTimes(stopped + 1);
    expect(deleteArtifact.mock.calls.at(-1)?.[1]?.key).toBe(stoppedKey);
    expect(screen.queryByRole("alert")).toBeNull();
    // The delete landed, so the page read the document list again, which no longer holds it.
    expect(screen.queryByRole("heading", { name: "Lauch notes" })).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
    realClock();
  }
});

/** A second document of the issue, which the reader moves to from the first. */
const releaseNotes = document({
  id: "artifact-2",
  name: "Release notes",
  ref_key: "CORE-1/release-notes",
  slug: "release-notes",
});

// One header is drawn for one document after another as the route moves, and a refusal belongs
// to the document whose delete it refused. The reader who moves on from that document is shown
// none of it, and Delete there deletes the document now shown: a Retry of the refused delete
// would ask for it again, refused the same way each time, and this document could not be
// deleted.
test("after a refused delete, the next document's page shows no refusal and its Delete deletes it", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [document(), releaseNotes];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new ApiError(409, {
      code: "ARTIFACT_NOT_DELETABLE",
      error: "artifact lauch-notes (Lauch notes) is not deletable: it plays the plan role",
    })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const dialog = await deleteThrough(user);
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("is not deletable");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("alert")).toHaveTextContent("is not deletable");

    await user.click(screen.getByRole("link", { name: "Release notes" }));
    await screen.findByRole("heading", { name: "Release notes" });
    expect(screen.queryByRole("alert")).toBeNull();

    deleteArtifact.mockImplementation(() => {
      stored = [document()];
      return Promise.resolve();
    });
    await deleteThrough(user);

    await waitFor(() => expect(deleteArtifact).toHaveBeenCalledTimes(2));
    expect(deleteArtifact).toHaveBeenLastCalledWith("artifact-2", keyedAttempt);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

// A delete lands when Dispatch answers it, by when the reader may have moved to another
// document. The way back to the deleted document's address is for a reader still on its page:
// one who moved on stays on the page they moved to, which is still there.
test("a delete that lands after the reader moved to another document leaves them on that one", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [document(), releaseNotes];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(async () => {
    await landed;
    stored = [releaseNotes];
  });
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await deleteThrough(user);
    await waitFor(() => expect(deleteArtifact).toHaveBeenCalledWith("artifact-1", keyedAttempt));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Cancel" }));

    await user.click(screen.getByRole("link", { name: "Release notes" }));
    await screen.findByRole("heading", { name: "Release notes" });
    await act(async () => land());
    await waitFor(() => expect(view.queryClient.isMutating()).toBe(0));

    expect(screen.getByTestId("location").textContent).toBe(pathOf(releaseNotes));
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

// The submit is held while its correction is out (`aria-disabled`) and the Title box stays
// enabled, so a correction keeps the focus in the form until it lands. The reader's own press
// takes the form away then, and the form hands that focus back to Correct title as it closes.
test("a correction that lands with the focus still in its form gives the focus back to Correct title", async () => {
  const user = userEvent.setup();
  let stored = document();
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve([stored])
  );
  const held = heldAnswers();
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input) =>
    held.answer(() => {
      stored = { ...stored, name: input.name };
      return stored;
    })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    await saveTitle(user, "Launch notes");
    await waitFor(() => expect(renameArtifact).toHaveBeenCalledTimes(1));
    expect(
      screen.getByRole("form", { name: "Correct title" }).contains(window.document.activeElement),
      "the correction going out took the focus out of the form"
    ).toBe(true);

    await held.give();
    expect(await screen.findByRole("heading", { name: "Launch notes" })).not.toBeNull();
    expect(screen.queryByRole("form", { name: "Correct title" })).toBeNull();
    expect(screen.getByRole("button", { name: "Correct title" })).toHaveFocus();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
  }
});

// A focus on the page's body as a correction lands says only that a control went, not who took
// it. Here the reader moved to the link of the issue's other document while the correction was
// out, and that document was then removed in another session, which took its link away: the
// issue's document list, read again as the live feed has the page read it, leaves it out. The
// form closing as the correction lands leaves that focus on the body, as every page of Dispatch
// leaves a loss no act of the reader's caused, rather than giving it to Correct title.
test("a correction that lands after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [document(), releaseNotes];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const held = heldAnswers();
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input) =>
    held.answer(() => {
      const renamed = document({ name: input.name });
      stored = stored.map((each) => (each.id === renamed.id ? renamed : each));
      return renamed;
    })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    await saveTitle(user, "Launch notes");
    await waitFor(() => expect(renameArtifact).toHaveBeenCalledTimes(1));

    const other = screen.getByRole("link", { name: "Release notes" });
    act(() => other.focus());
    stored = [document()];
    await act(() => view.queryClient.refetchQueries({ queryKey: ["artifacts", "CORE-1"] }));
    expect(other, "the list read again still draws the document removed").not.toBeInTheDocument();
    expect(
      window.document.activeElement,
      "the other document's link went with the focus elsewhere"
    ).toBe(window.document.body);

    await held.give();
    expect(await screen.findByRole("heading", { name: "Launch notes" })).not.toBeNull();
    expect(screen.queryByRole("form", { name: "Correct title" })).toBeNull();
    await afterFrameAndTasks();
    expect(
      window.document.activeElement,
      "the correction landing took the focus off the page's body a live update had left it on"
    ).toBe(window.document.body);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
  }
});

// A correction belongs to the document it was made on, as a delete does: the open form, the
// title typed into it and what became of its Save. Here Dispatch had not answered it when the
// reader stopped it. The reader who moves on to the next document is shown none of it, and Save
// there corrects the document now shown, to the title typed for it: the form left open would
// rename this document to the other's title, the heading under it already this one's.
test("after a stopped correction, the next document's page shows none of it and Save renames that document", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let stored: Artifact[] = [document(), releaseNotes];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  // Once the line is up, each answer is held for the case to give (`heldAnswers`).
  const held = heldAnswers();
  let answering = false;
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((id, input) => {
    if (!answering) {
      return Promise.reject(
        new NetworkError(`/api/v1/artifacts/${id}`, new TypeError("Failed to fetch"))
      );
    }
    stored = stored.map((each) => (each.id === id ? { ...each, name: input.name } : each));
    const renamed = stored.find((each) => each.id === id) ?? releaseNotes;
    return held.answer(() => renamed);
  });
  const view = renderPage(documentPath);
  view.queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    await saveTitle(user, "Launch notes");
    await stopTheLateWrite(view.queryClient);
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Dispatch has not confirmed the title “Launch notes”"
    );

    await user.click(screen.getByRole("link", { name: "Release notes" }));
    await screen.findByRole("heading", { name: "Release notes" });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("form", { name: "Correct title" })).toBeNull();

    answering = true;
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveValue("Release notes");
    await saveTitle(user, "Release plan");
    await held.give();
    await tick(1_000);

    expect(renameArtifact).toHaveBeenLastCalledWith(
      "artifact-2",
      { name: "Release plan" },
      keyedAttempt
    );
    expect(renameArtifact).not.toHaveBeenCalledWith(
      "artifact-2",
      { name: "Launch notes" },
      keyedAttempt
    );
    expect(screen.getByRole("heading", { name: "Release plan" })).not.toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
    realClock();
  }
});

// A delete the reader stopped may have been made, so the dialog does not say it failed. Its
// Delete is the Retry (`retry`), so the dialog says what a press of Delete does with the stopped
// delete, and the document stays.
test("a delete the reader stopped says Delete makes it again, not that it failed", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new NetworkError("/api/v1/artifacts/artifact-1", new TypeError("Failed to fetch"))
  );
  const view = renderPage(documentPath);
  view.queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const dialog = await deleteThrough(user);
    await stopTheLateWrite(view.queryClient);

    expect(within(dialog).getByRole("alert").textContent).toBe(
      stoppedWriteNote("the delete of “Lauch notes”", "made", {
        again: "Delete",
        method: "DELETE",
        stopped: new SendStoppedError(),
      })
    );
    expect(screen.getByRole("heading", { name: "Lauch notes" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
    realClock();
  }
});

// A closed issue takes no correction, as it takes no upload: the control says why before it is
// pressed, and pressing it writes nothing. A document of a closed issue is deleted as one of an
// open issue is, so its Delete is offered and asks.
test("a closed issue refuses the correction on the document's own page and offers the delete", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const renameArtifact = spyOn(api, "renameArtifact").mockResolvedValue(document());
  const view = renderPage(documentPath, true);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const correct = screen.getByRole("button", { name: "Correct title" });
    const remove = screen.getByRole("button", { name: "Delete" });
    expect(correct).toHaveAttribute("aria-disabled", "true");
    expect(correct).toHaveAttribute(
      "title",
      "This issue is closed. Reopen it to correct the title."
    );
    expect(remove).not.toHaveAttribute("aria-disabled");
    expect(remove).not.toHaveAttribute("title");

    await user.click(correct);
    expect(screen.queryByRole("form", { name: "Correct title" })).not.toBeInTheDocument();
    expect(renameArtifact).not.toHaveBeenCalled();
    await user.click(remove);
    expect(screen.getByRole("dialog", { name: "Delete Lauch notes?" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
  }
});

// A project's document is deleted as an issue's is: the header that covers both pages offers the
// correction there and the delete. A document that plays a role, here an issue's plan, is
// refused whatever state it is in, so it is offered no delete.
test("a project document's page offers the correction and the delete, and a role document no delete", async () => {
  const projectDocument = document({
    issue_key: null,
    ref_key: "CORE/lauch-notes",
  });
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([projectDocument]);
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    expect(screen.getByRole("button", { name: "Correct title" })).not.toBeNull();
    expect(screen.getByRole("button", { name: "Delete" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
  }

  const plan = document({
    name: "plan.md",
    ref_key: "CORE-1/plan-md",
    role: "plan",
    slug: "plan-md",
  });
  const listPlan = spyOn(api, "listArtifacts").mockResolvedValue([plan]);
  const planPage = renderPage(buildIssuePath({ key: "CORE-1", kind: "artifact", slug: "plan-md" }));

  try {
    await screen.findByRole("heading", { name: "plan.md" });
    expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
  } finally {
    planPage.unmount();
    listPlan.mockRestore();
  }
});

/** A document its delete marked, as the list with the deleted documents answers it. */
const deletedNotes = document({
  deleted_at: "2026-11-30T10:00:00Z",
  deleted_by: { id: "bob", kind: "user" },
});

/** The deleted page of `artifact`, under a query client and a router of its own. */
function renderDeletedPage(artifact: Artifact) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[documentPath]}>
      <QueryClientProvider client={queryClient}>
        <DeletedDocument artifact={artifact} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, queryClient };
}

// The deleted page says who deleted the document and when, with none of its text, and offers
// Restore. A restore Dispatch refuses shows its own words beside Restore, which is its Retry,
// and the page stays as it was.
test("the deleted page names who deleted it, and a refused restore shows the server's words", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const refusal = "artifact not found";
  const restoreArtifact = spyOn(api, "restoreArtifact").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: refusal })
  );
  const view = renderDeletedPage(deletedNotes);

  try {
    const page = screen.getByRole("region", { name: "Lauch notes" });
    expect(page.textContent).toContain("Deleted by bob at ");
    expect(within(page).getByText((_, element) => element?.tagName === "TIME")).toHaveAttribute(
      "datetime",
      "2026-11-30T10:00:00Z"
    );
    await user.click(within(page).getByRole("button", { name: "Restore" }));

    await waitFor(() => expect(restoreArtifact).toHaveBeenCalledWith("artifact-1", keyedAttempt));
    expect(await within(page).findByRole("alert")).toHaveTextContent(refusal);
    expect(within(page).getByRole("button", { name: "Restore" })).not.toBeNull();
    expect(page.textContent).toContain("Deleted by bob at ");
  } finally {
    view.unmount();
    view.queryClient.clear();
    listAgents.mockRestore();
    restoreArtifact.mockRestore();
  }
});

// The spec's name is how the spec is written whole, so the server refuses a correction of it
// whatever name the press carries: its header offers no correction, where an ordinary
// document's header offers one.
test("the issue's spec offers no correction and an ordinary document does", async () => {
  const spec = document({
    name: "spec.md",
    primary: true,
    ref_key: "CORE-1/spec",
    slug: "spec",
  });
  const listSpec = spyOn(api, "listArtifacts").mockResolvedValue([spec]);
  const specPage = renderPage(buildIssuePath({ key: "CORE-1", kind: "artifact", slug: "spec" }));

  try {
    await screen.findByRole("heading", { name: "spec.md" });
    expect(screen.queryByRole("button", { name: "Correct title" })).not.toBeInTheDocument();
  } finally {
    specPage.unmount();
    listSpec.mockRestore();
  }

  const listDocument = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const documentPage = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    expect(screen.getByRole("button", { name: "Correct title" })).not.toBeNull();
  } finally {
    documentPage.unmount();
    listDocument.mockRestore();
  }
});
