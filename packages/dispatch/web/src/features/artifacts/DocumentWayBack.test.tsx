import { beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, useLocation } from "react-router-dom";

import { documentRow } from "../../__tests__/document-rows";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { tabComesBackTo } from "../../__tests__/held-press";
import { details } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { Artifact, ArtifactV2, IssueDetails } from "../../api/types";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { heldLanding } from "../inbox/held-landing-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { issue, specArtifact } from "../margin/margin-fixture";
import {
  errorControlOf,
  focusAt,
  openWholePage,
  pressFromKeys,
  projectDocument,
} from "../margin/whole-page-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { stoppedWriteNote } from "../writes/keyed-write";
import { ArtifactHeader } from "./ArtifactHeader";
import { DeletedDocument } from "./DeletedDocument";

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
    artifactId: "artifact-1",
    connection: "connected",
    copyBlockLink: () => Promise.resolve(true),
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versions: [],
  };
}

function namingHeader() {
  const artifact = document({ primary: true });
  const client = new QueryClient();
  const requestNamedVersion = mock(() => {});
  const header = (state: { isClosed?: boolean; isNamingVersion?: boolean }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ArtifactHeader
          read={["artifact", artifact.id]}
          artifact={artifact}
          highlight={false}
          isClosed={state.isClosed}
          showVersionPicker={false}
          toolbar={{
            ...toolbar(),
            isNamingVersion: state.isNamingVersion ?? false,
            requestNamedVersion,
          }}
          version={undefined}
        >
          {null}
        </ArtifactHeader>
      </MemoryRouter>
    </QueryClientProvider>
  );
  return { header, requestNamedVersion };
}

test("Name version says it is busy while the version is named, and a press then asks for no other name", async () => {
  const user = userEvent.setup();
  const { header, requestNamedVersion } = namingHeader();
  const view = render(header({}));
  try {
    const opener = screen.getByRole("button", { name: "Name version" });
    await user.click(opener);
    expect(requestNamedVersion).toHaveBeenCalledTimes(1);

    view.rerender(header({ isNamingVersion: true }));
    expect(opener.textContent).toBe("Naming…");
    expect(opener).toHaveAccessibleName("Naming…");
    expect(opener).toHaveAttribute("aria-disabled", "true");
    expect(opener).toHaveFocus();
    await user.click(opener);
    await user.keyboard("{Enter}");
    expect(requestNamedVersion).toHaveBeenCalledTimes(1);
    expect(await tabComesBackTo(user, opener)).toBe(true);
  } finally {
    view.unmount();
  }
});

test("on a closed issue Name version takes the focus and says why it is refused, and a press opens no dialog", async () => {
  const user = userEvent.setup();
  const { header, requestNamedVersion } = namingHeader();
  const view = render(header({ isClosed: true }));
  try {
    const opener = screen.getByRole("button", { name: "Name version" });
    act(() => opener.focus());
    expect(opener).toHaveFocus();
    expect(opener).toHaveAttribute("aria-disabled", "true");
    expect(opener).toHaveAccessibleDescription(
      "This issue is closed. Reopen it to name a version."
    );
    expect(opener).toHaveAttribute("title", "This issue is closed. Reopen it to name a version.");

    await user.keyboard("{Enter}");
    await user.click(opener);
    expect(
      requestNamedVersion,
      "a refused press asked for the naming dialog"
    ).not.toHaveBeenCalled();
    expect(await tabComesBackTo(user, opener)).toBe(false);
  } finally {
    view.unmount();
  }
});

function Location(): ReactNode {
  const { pathname, search } = useLocation();
  return <output data-testid="location">{`${pathname}${search}`}</output>;
}

function pathOf(artifact: Artifact): string {
  return buildIssuePath({ key: "CORE-1", kind: "artifact", slug: artifact.slug });
}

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
          read={["artifact", artifact.id]}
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

test("the correction sends the rename and shows the new title with no reload", async () => {
  const user = userEvent.setup();
  let stored = document();
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve([stored])
  );
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input) => {
    stored = { ...stored, name: input.name };
    return Promise.resolve(documentRow(stored));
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
    expect(await screen.findByRole("heading", { name: "Launch notes" })).not.toBeNull();
    expect(screen.getByTestId("location").textContent).toBe(documentPath);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
  }
});

async function saveTitle(user: UserEvent, title: string): Promise<void> {
  const field = screen.getByRole("textbox", { name: "Title" });
  await user.clear(field);
  await user.click(field);
  await user.paste(title);
  await user.click(screen.getByRole("button", { name: "Save" }));
}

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

test("correcting the title back to one a stopped correction carried goes under its own key and lands", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let stored = document();
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve([stored])
  );
  const answers = new Map<string, ArtifactV2>();
  const held = heldAnswers();
  let answering = false;
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input, bounds) => {
    const key = bounds?.key ?? "";
    let answer = answers.get(key);
    if (answer === undefined) {
      stored = { ...stored, name: input.name };
      answer = documentRow(stored);
      answers.set(key, answer);
    }
    return answering
      ? held.answer(() => answer)
      : Promise.reject(
          new NetworkError("/api/v2/artifacts/artifact-1", new TypeError("Failed to fetch"))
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

test.each(lateEndings)(
  "a correction %s reads the document again, so the heading shows the title Dispatch holds",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    let stored = document();
    const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
      Promise.resolve([stored])
    );
    const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input) => {
      stored = { ...stored, name: input.name };
      return Promise.reject(
        new NetworkError("/api/v2/artifacts/artifact-1", new TypeError("Failed to fetch"))
      );
    });
    const view = renderPage(documentPath);
    view.queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

    try {
      await screen.findByRole("heading", { name: "Lauch notes" });
      await user.click(screen.getByRole("button", { name: "Correct title" }));
      await saveTitle(user, "Launch notes");
      await end(view.queryClient, renameArtifact);

      expect(stored.name).toBe("Launch notes");
      expect(screen.getByRole("heading", { name: "Launch notes" })).not.toBeNull();
      const said = screen
        .getByRole("form", { name: "Correct title" })
        .querySelector('[role="alert"]');
      expect(said?.textContent).toBe(
        stoppedWriteNote("the title “Launch notes”", "saved", {
          anew: "The heading reads the title again from Dispatch: where it does not show this one, Save sends it again as a new correction.",
          stopped,
        })
      );
    } finally {
      view.unmount();
      listArtifacts.mockRestore();
      renameArtifact.mockRestore();
      realClock();
    }
  }
);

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

async function deleteThrough(user: UserEvent): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: "Delete" }));
  const dialog = screen.getByRole("dialog", { name: /^Delete / });
  await user.click(within(dialog).getByRole("button", { name: "Delete" }));
  return dialog;
}

test("the delete asks first, says the removal is permanent, sends the delete and leaves the person on the document's address", async () => {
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
      "Delete Lauch notes?Removal is permanent: Dispatch keeps no copy of this document, and nothing brings it back."
    );
    await user.click(within(asked).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(deleteArtifact).not.toHaveBeenCalled();
    await deleteThrough(user);

    await waitFor(() => expect(deleteArtifact).toHaveBeenCalledWith("artifact-1", keyedAttempt));
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe(documentPath));
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Lauch notes" })).toBeNull());
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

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
        read={["artifact", artifact.id]}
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
        {}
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

test("a refused delete shows the server's own sentence in the dialog and the document stays", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const refusal = "artifact lauch-notes (Lauch notes) is not untouched: it holds written text";
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new ApiError(409, { code: "ARTIFACT_NOT_UNTOUCHED", error: refusal })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const dialog = await deleteThrough(user);

    expect(await within(dialog).findByRole("alert")).toHaveTextContent(refusal);
    expect(screen.getByRole("dialog", { name: "Delete Lauch notes?" })).toBe(dialog);
    expect(screen.getByRole("heading", { hidden: true, name: "Lauch notes" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("a delete refused as deleted shows the server's words in the dialog", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const refusal =
    "artifact lauch-notes (Lauch notes) was deleted by user bob at 2026-11-30T10:00:00Z, and this Dispatch does not restore documents yet";
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new ApiError(410, { code: "ARTIFACT_DELETED", error: refusal })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const dialog = await deleteThrough(user);

    expect(await within(dialog).findByRole("alert")).toHaveTextContent(refusal);
    expect(screen.getByRole("heading", { hidden: true, name: "Lauch notes" })).not.toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
  }
});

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
    const opener = screen
      .getAllByRole("button", { hidden: true, name: "Deleting…" })
      .find((button) => !dialog.contains(button));
    expect(opener).toHaveAttribute("aria-disabled", "true");
    expect(opener).toHaveAttribute("aria-busy", "true");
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

test("Delete after a stopped delete that landed takes the not-found as done", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let stored: Artifact[] = [document()];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const held = heldAnswers();
  let answering = false;
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
    if (!answering) {
      stored = [];
      return Promise.reject(
        new NetworkError("/api/v2/artifacts/artifact-1", new TypeError("Failed to fetch"))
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
    const stoppedKey = deleteArtifact.mock.calls[0]?.[1]?.key;
    const stopped = deleteArtifact.mock.calls.length;

    answering = true;
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
    await held.give();
    await tick(1_000);

    expect(deleteArtifact).toHaveBeenCalledTimes(stopped + 1);
    expect(deleteArtifact.mock.calls.at(-1)?.[1]?.key).toBe(stoppedKey);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Lauch notes" })).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    deleteArtifact.mockRestore();
    realClock();
  }
});

const releaseNotes = document({
  id: "artifact-2",
  name: "Release notes",
  ref_key: "CORE-1/release-notes",
  slug: "release-notes",
});

test("after a refused delete, the next document's page shows no refusal and its Delete deletes it", async () => {
  const user = userEvent.setup();
  let stored: Artifact[] = [document(), releaseNotes];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new ApiError(409, {
      code: "ARTIFACT_NOT_UNTOUCHED",
      error: "artifact lauch-notes (Lauch notes) is not untouched: it holds written text",
    })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    const dialog = await deleteThrough(user);
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("is not untouched");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("alert")).toHaveTextContent("is not untouched");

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
      return documentRow(stored);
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

test("the title form's Cancel keeps the focus and closes nothing while the correction is out", async () => {
  const user = userEvent.setup();
  let stored = document();
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve([stored])
  );
  const held = heldAnswers();
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((_id, input) =>
    held.answer(() => {
      stored = { ...stored, name: input.name };
      return documentRow(stored);
    })
  );
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    await user.click(screen.getByRole("button", { name: "Correct title" }));
    await saveTitle(user, "Launch notes");
    await waitFor(() => expect(renameArtifact).toHaveBeenCalledTimes(1));

    const cancel = screen.getByRole("button", { name: "Cancel" });
    expect(cancel).toHaveAttribute("aria-disabled", "true");
    await user.click(cancel);
    await user.keyboard("{Enter}");
    expect(cancel).toHaveFocus();
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveValue("Launch notes");

    await held.give();
    expect(await screen.findByRole("heading", { name: "Launch notes" })).not.toBeNull();
    expect(screen.getByRole("button", { name: "Correct title" })).toHaveFocus();
    expect(renameArtifact).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
  }
});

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
      return documentRow(renamed);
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

test("after a stopped correction, the next document's page shows none of it and Save renames that document", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let stored: Artifact[] = [document(), releaseNotes];
  const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() =>
    Promise.resolve(stored)
  );
  const held = heldAnswers();
  let answering = false;
  const renameArtifact = spyOn(api, "renameArtifact").mockImplementation((id, input) => {
    if (!answering) {
      return Promise.reject(
        new NetworkError(`/api/v2/artifacts/${id}`, new TypeError("Failed to fetch"))
      );
    }
    stored = stored.map((each) => (each.id === id ? { ...each, name: input.name } : each));
    const renamed = stored.find((each) => each.id === id) ?? releaseNotes;
    return held.answer(() => documentRow(renamed));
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

// If this test fails because it is brittle, delete it.
test.each(lateEndings)(
  "a delete %s says Delete makes it again, not that it failed",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
    const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
      new NetworkError("/api/v2/artifacts/artifact-1", new TypeError("Failed to fetch"))
    );
    const view = renderPage(documentPath);
    view.queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

    try {
      await screen.findByRole("heading", { name: "Lauch notes" });
      const dialog = await deleteThrough(user);
      await end(view.queryClient, deleteArtifact);

      expect(within(dialog).getByRole("alert").textContent).toBe(
        stoppedWriteNote("the delete of “Lauch notes”", "made", {
          again: "Delete",
          method: "DELETE",
          stopped,
        })
      );
      expect(screen.getByRole("heading", { hidden: true, name: "Lauch notes" })).not.toBeNull();
    } finally {
      view.unmount();
      listArtifacts.mockRestore();
      deleteArtifact.mockRestore();
      realClock();
    }
  }
);

test("a closed issue refuses the correction and the delete on the document's own page", async () => {
  const user = userEvent.setup();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([document()]);
  const renameArtifact = spyOn(api, "renameArtifact").mockResolvedValue(documentRow(document()));
  const deleteArtifact = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);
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
    expect(remove).toHaveAttribute("aria-disabled", "true");
    expect(remove).toHaveAttribute(
      "title",
      "This issue is closed. Reopen it to delete this document."
    );

    await user.click(correct);
    expect(screen.queryByRole("form", { name: "Correct title" })).not.toBeInTheDocument();
    expect(renameArtifact).not.toHaveBeenCalled();
    await user.click(remove);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(deleteArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    renameArtifact.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("a project document's page offers the correction and no delete, and a role document no delete", async () => {
  const projectDocument = document({
    issue_key: null,
    ref_key: "CORE/lauch-notes",
  });
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([projectDocument]);
  const view = renderPage(documentPath);

  try {
    await screen.findByRole("heading", { name: "Lauch notes" });
    expect(screen.getByRole("button", { name: "Correct title" })).not.toBeNull();
    expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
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

const deletedNotes = document({
  deleted_at: "2026-11-30T10:00:00Z",
  deleted_by: { id: "bob", kind: "user" },
});

function renderDeletedPage(artifact: Artifact) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={[documentPath]}>
      <QueryClientProvider client={queryClient}>
        <DeletedDocument artifact={artifact} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, queryClient };
}

test("the deleted page names who deleted it, says documents are not restored, and offers no Restore", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = renderDeletedPage(deletedNotes);

  try {
    const page = screen.getByRole("region", { name: "Lauch notes" });
    expect(page.textContent).toContain("Deleted by bob at ");
    expect(within(page).getByText((_, element) => element?.tagName === "TIME")).toHaveAttribute(
      "datetime",
      "2026-11-30T10:00:00Z"
    );
    expect(within(page).getByText("This Dispatch does not restore documents yet.")).not.toBeNull();
    expect(within(page).queryByRole("button", { name: "Restore" })).toBeNull();
  } finally {
    view.unmount();
    view.queryClient.clear();
    listAgents.mockRestore();
  }
});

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

const notes: Artifact = {
  ...specArtifact,
  id: "artifact-2",
  name: "Lauch notes",
  primary: false,
  ref_key: "CORE-1/lauch-notes",
  slug: "lauch-notes",
};

const DOCUMENT_PRESSES = {
  "Correct title's Save": async (user) => {
    await pressFromKeys(user, await screen.findByRole("button", { name: "Correct title" }));
    await user.type(screen.getByRole("textbox", { name: "Title" }), " again");
    await pressFromKeys(user, screen.getByRole("button", { name: "Save" }));
  },
  "Correct title, sent from its box": async (user) => {
    await pressFromKeys(user, await screen.findByRole("button", { name: "Correct title" }));
    await user.type(screen.getByRole("textbox", { name: "Title" }), " again{Enter}");
  },
  Delete: async (user) => {
    await pressFromKeys(user, await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete Lauch notes?" });
    await pressFromKeys(user, within(dialog).getByRole("button", { name: "Delete" }));
  },
} satisfies Record<string, (user: UserEvent) => Promise<void>>;

test.each([
  ["Correct title's Save", "the old issue page", 404],
  ["Correct title's Save", "a project document", 403],
  ["Correct title's Save", "a project document", 404],
  ["Correct title, sent from its box", "the old issue page", 404],
  ["Correct title, sent from its box", "a project document", 403],
  ["Correct title, sent from its box", "a project document", 404],
  ["Delete", "the old issue page", 404],
] as const)(
  "%s on %s hands the focus to the error's control when Dispatch answers the page's read after it with %i",
  async (control, page, status) => {
    const user = userEvent.setup();
    const whole = openWholePage(page, {
      ...(page === "the old issue page" ? { address: documentPath } : {}),
      document: { ...projectDocument, name: "Lauch notes" },
      of: { ...issue, artifacts: [specArtifact, notes] },
    });
    const landing = heldLanding(() => whole.holdRereads("page"));
    const writes = [
      spyOn(api, "renameArtifact").mockImplementation((_id, { name }) =>
        landing.answer(documentRow({ ...notes, name }))
      ),
      spyOn(api, "deleteArtifact").mockImplementation(() => landing.answer(undefined)),
    ];
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      await whole.syncDocuments();
      await DOCUMENT_PRESSES[control](user);
      await landing.land();
      await whole.refuseRereads(status);
      const error = await errorControlOf(page, "page", status);
      await afterFrameAndTasks();
      expect(focusAt(error, "the error's control")).toBe("the error's control");
    } finally {
      whole.restore();
      stopFocusFixup();
      for (const write of writes) write.mockRestore();
    }
  }
);
