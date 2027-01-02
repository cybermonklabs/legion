import { expect, jest, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { pendingPictureAddress } from "@legion/contracts/dispatch-text-rules";
import type { FileInsertion, PendingPicture, RetryPlace } from "@legion/proof-editor";
import { createEditingSession, type EditingSession } from "@legion/proof-editor/editing-session";
import { TextSelection, Y } from "@legion/proof-editor/testing";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import { Activity, type ComponentType, Fragment, type ReactNode, StrictMode } from "react";
import { quietConsoleError } from "../../__tests__/act-warnings";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import type { ArtifactOwner } from "../../api/client";
import { pageFailedText } from "../../theme/classes";
import { pageMutedText } from "../../theme/shell-classes";
import { renderWith, UPLOADED } from "../artifacts/artifact-upload-fixture";
import { NoTooltips } from "../issue-page/NoTooltips";
import {
  FIRST_BACKOFF_MS,
  SendExpiredError,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { DocumentInsertions } from "./DocumentInsertions";
import { createEditor, type EditorHandle } from "./editor";
import { compiledBlockSchema } from "./schema";

const ISSUE = { issue: "CORE-1" };
const PROJECT = { project: "CORE" };
const REFUSAL = "This file is larger than the upload limit.";
const CLOSED = "This issue is closed.";
const PLACE: RetryPlace = { tname: "prosemirror", assoc: 0 };
const EDITOR_OPTIONS = {
  blockSchema: compiledBlockSchema,
  onAskBlockHosts: () => {},
  undo: "shared",
  user: { color: "#0369a1", name: "alice" },
  watchPicture: () => () => {},
} as const;

function png(bytes = "png"): File {
  return new File([bytes], "shot.png", { type: "image/png" });
}

function pending(file: File, id = 1): PendingPicture {
  return {
    address: pendingPictureAddress(`00000000-0000-4000-8000-${String(id).padStart(12, "0")}`),
    name: file.name,
  };
}

function artifactAnswer(slug = "shot-png", version = 2, replayed = false): Response {
  return Response.json(
    {
      artifact: { ...UPLOADED.artifact, slug },
      version: { ...UPLOADED.version, number: version },
    },
    { headers: replayed ? { "Idempotency-Replayed": "?1" } : undefined, status: 201 }
  );
}

function refusal(error = REFUSAL, status = 413, code = "ARTIFACT_TOO_LARGE"): Response {
  return Response.json({ code, error }, { status });
}

interface Attempt {
  readonly key: string | null;
  readonly name: FormDataEntryValue | null;
  readonly bytes: string;
  readonly path: string;
  answer(response: Response): void;
}

function uploadRoute() {
  const attempts: Attempt[] = [];
  async function record(request: Request) {
    const form = await request.formData();
    const file = form.get("file");
    if (!(file instanceof Blob)) throw new Error("the upload did not carry a file");
    const { promise, resolve } = Promise.withResolvers<Response>();
    attempts.push({
      answer: resolve,
      bytes: await file.text(),
      key: request.headers.get("Idempotency-Key"),
      name: form.get("name"),
      path: new URL(request.url).pathname,
    });
    return promise;
  }
  answerRequests(
    http.post("/api/v2/issues/CORE-1/artifacts", ({ request }) => record(request)),
    http.post("/api/v2/projects/CORE/artifacts", ({ request }) => record(request)),
    http.get("/api/v2/request-keys/:key/received", () =>
      HttpResponse.json({ length: 0, received: 0 })
    )
  );
  return {
    attempts,
    async at(index: number) {
      await onRealTurns(() => attempts.length > index, `upload attempt ${index + 1}`);
      return attempts[index];
    },
  };
}

async function respond(attempt: Attempt, response: Response) {
  await act(async () => {
    attempt.answer(response);
  });
}

async function stopUpload(attempt: Attempt, queryClient: QueryClient) {
  answerRequests(
    http.get(`/api/v2/request-keys/${attempt.key}/received`, () =>
      HttpResponse.json(
        {
          code: "KEY_NOT_RECEIVING",
          detail: "not receiving",
          error: "not receiving",
          status: 404,
          title: "Not Found",
          type: "about:blank",
        },
        { headers: { "Content-Type": "application/problem+json" }, status: 404 }
      )
    )
  );
  await stopTheLateWrite(queryClient);
}

function renderInsertions(
  editor: EditorHandle,
  owner: ArtifactOwner = ISSUE,
  Frame: ComponentType<{ children: ReactNode }> = Fragment
) {
  const session = createEditingSession("artifact-1");
  const tree = (
    handle: EditorHandle | undefined,
    enabled: boolean,
    key: string,
    hidden = false
  ) => (
    <StrictMode>
      <Frame>
        <Activity mode={hidden ? "hidden" : "visible"}>
          <DocumentInsertions
            key={key}
            editor={handle}
            enabled={enabled}
            menus
            owner={owner}
            session={{ current: session }}
          />
        </Activity>
      </Frame>
    </StrictMode>
  );
  const view = renderWith(tree(editor, true, "first"));
  return {
    ...view,
    session,
    show(handle: EditorHandle | undefined, enabled = true, key = "first", hidden?: boolean) {
      view.rerender(
        <QueryClientProvider client={view.queryClient}>
          {tree(handle, enabled, key, hidden)}
        </QueryClientProvider>
      );
    },
    async settled() {
      await onRealTurns(
        () => view.queryClient.getMutationCache().getAll().at(-1)?.state.status === "success",
        "the upload mutation to settle"
      );
    },
  };
}

async function fakeEditor() {
  const fake = fakeDocumentRuntime();
  const ydoc = new Y.Doc();
  const handle = await fake.runtime.createEditor(document.createElement("div"), {
    ...EDITOR_OPTIONS,
    ydoc,
  });
  return {
    handle,
    editor: fake.editors[0],
    dispose() {
      void handle.destroy();
      ydoc.destroy();
    },
    receive(insertions: readonly FileInsertion[]) {
      const host = fake.editors[0].insertHost;
      expect(host).toBeTruthy();
      act(() => host?.receiveFiles(insertions));
    },
  };
}

async function start(owner: ArtifactOwner = ISSUE, Frame?: ComponentType<{ children: ReactNode }>) {
  const route = uploadRoute();
  const fake = await fakeEditor();
  const view = renderInsertions(fake.handle, owner, Frame);
  const file = png();
  const picture = pending(file);
  fake.receive([{ file, picture }]);
  const attempt = await route.at(0);
  return { ...fake, attempt, picture, route, view, address: picture.address };
}

function openSession(session: EditingSession): () => boolean {
  let closed = false;
  session.open({
    destroy() {
      closed = true;
    },
    saved: async () => ({ unsaved: [] }),
    unsavedRows: () => [],
  });
  return () => closed;
}

const retryButton = () => screen.queryByRole("button", { name: "Retry" });
const uploading = () => screen.queryByText("Uploading file…");
const stored = (name = "shot.png", slug = "shot-png", version = 2) =>
  `![${name}](dispatch://CORE-1/artifact/${slug}@v${version})`;

async function showReason(reason = REFUSAL) {
  await onRealTurns(() => screen.queryByText(reason) !== null, reason);
  expect(screen.getByRole("alert")).toHaveTextContent(reason);
}

async function withLiveEditors(
  run: (options: {
    makeEditor: () => Promise<EditorHandle>;
    paste: (handle: EditorHandle, file: File) => void;
  }) => Promise<void>
) {
  const ydoc = new Y.Doc();
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("catXhat")]);
  ydoc.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const editors: EditorHandle[] = [];
  const roots: HTMLElement[] = [];
  try {
    await run({
      async makeEditor() {
        const root = document.body.appendChild(document.createElement("div"));
        roots.push(root);
        const editor = await createEditor(root, { ...EDITOR_OPTIONS, ydoc });
        editor.reveal();
        editors.push(editor);
        return editor;
      },
      paste(handle, file) {
        const { view } = handle;
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 7)));
        const clipboardData = new window.DataTransfer();
        clipboardData.items.add(file);
        const event = new window.ClipboardEvent("paste", { clipboardData, cancelable: true });
        act(() => view.dispatchEvent(event));
        expect(event.defaultPrevented).toBe(true);
      },
    });
  } finally {
    for (const editor of editors) await editor.destroy();
    for (const root of roots) root.remove();
    ydoc.destroy();
  }
}

test("P1: a paste inserts the pending picture before the request and shows its upload status", async () => {
  const route = uploadRoute();
  await withLiveEditors(async ({ makeEditor, paste }) => {
    const editor = await makeEditor();
    const view = renderInsertions(editor);
    try {
      paste(editor, png());
      expect(editor.getMarkdown()).toMatch(/catXha!\[shot\.png\]\(pending-upload\\?:[0-9a-f-]+\)t/);
      expect(route.attempts).toHaveLength(0);
      expect(uploading()).toBeInTheDocument();
      const request = await route.at(0);
      expect(request).toMatchObject({
        bytes: "png",
        name: "shot.png",
        path: "/api/v2/issues/CORE-1/artifacts",
      });
      await respond(request, artifactAnswer());
      await view.settled();
      expect(route.attempts).toHaveLength(1);
      expect(uploading()).toBeNull();
    } finally {
      view.unmount();
    }
  });
});

test("P4: a 413 removes the pending address and shows its reason and Retry", async () => {
  const { address, attempt, dispose, editor, view } = await start();
  try {
    editor.removePictureResult = PLACE;
    await respond(attempt, refusal());
    await showReason();
    expect(editor.removedPictures).toEqual([address]);
    expect(editor.resolvedPictures).toEqual([]);
    expect(retryButton()).toBeInTheDocument();
  } finally {
    view.unmount();
    dispose();
  }
});

test("P6: a Retry whose old place is gone sends nothing and leaves the reason without Retry", async () => {
  const { attempt, dispose, editor, picture, route, view } = await start();
  try {
    editor.removePictureResult = PLACE;
    editor.insertPictureResult = false;
    await respond(attempt, refusal());
    await showReason();
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    expect(editor.insertedPictures).toEqual([[PLACE, picture]]);
    expect(route.attempts).toHaveLength(1);
    expect(uploading()).toBeNull();
    expect(retryButton()).toBeNull();
    expect(screen.getByText(REFUSAL)).toBeInTheDocument();
  } finally {
    view.unmount();
    dispose();
  }
});

test.each([
  ["P7: 503", () => Response.json({ error: "try again" }, { status: 503 }), false],
  ["P9: a lost answer", () => HttpResponse.error(), true],
] as const)("%s retries under its key and resolves the picture", async (_name, first, replayed) => {
  const { address, attempt, dispose, editor, route, view } = await start();
  try {
    await respond(attempt, first());
    const again = await route.at(1);
    expect(again).toMatchObject({ bytes: attempt.bytes, key: attempt.key, name: attempt.name });
    expect(attempt.key).toBeString();
    expect(editor.removedPictures).toEqual([]);
    expect(editor.resolvedPictures).toEqual([]);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(uploading()).toBeInTheDocument();
    await respond(again, artifactAnswer("shot-png", 2, replayed));
    await view.settled();
    expect(editor.resolvedPictures).toEqual([[address, stored()]]);
    expect(uploading()).toBeNull();
    expect(route.attempts).toHaveLength(2);
  } finally {
    view.unmount();
    dispose();
  }
});

test.each([
  ["P8: a stopped upload", new SendStoppedError(), false],
  ["P8b: an expired upload", new SendExpiredError(), true],
] as const)("%s keeps the node and gives Retry the right key", async (_name, stopped, expired) => {
  jest.useFakeTimers();
  const route = uploadRoute();
  const fake = await fakeEditor();
  try {
    const view = renderInsertions(fake.handle);
    try {
      const file = png();
      const picture = pending(file);
      fake.receive([{ file, picture }]);
      const first = await route.at(0);
      expect(first.key).toBeString();
      if (expired) {
        jest.setSystemTime(Date.now() + IDEMPOTENCY_KEY_TTL_MS);
        await respond(first, refusal("try again", 503));
        const writes = writesOf(view.queryClient);
        await onRealTurns(
          () => writes.rows().some((write) => write.retried),
          "the 503 to reach the write store"
        );
        await tick(FIRST_BACKOFF_MS);
      } else {
        await stopUpload(first, view.queryClient);
      }
      expect(screen.getByRole("alert")).toHaveTextContent(
        stoppedWriteNote("the upload", "stored", { method: "POST", stopped })
      );
      expect(fake.editor.removedPictures).toEqual([]);
      const sent = route.attempts.length;
      await userOnFakeClock().click(screen.getByRole("button", { name: "Retry" }));
      const again = await route.at(sent);
      if (expired) expect(again.key).not.toBe(first.key);
      else expect(again.key).toBe(first.key);
      expect(again).toMatchObject({ bytes: first.bytes, name: first.name });
      expect(fake.editor.insertedPictures).toEqual([]);
      await respond(again, artifactAnswer());
      await view.settled();
      expect(fake.editor.resolvedPictures).toEqual([[picture.address, stored()]]);
    } finally {
      view.unmount();
    }
  } finally {
    for (const attempt of route.attempts) attempt.answer(refusal("try again", 503));
    fake.dispose();
    realClock();
  }
});

test("P8d: on the new issue page the upload's line and its refusal have the page's colours", async () => {
  const { attempt, dispose, editor, view } = await start(ISSUE, NoTooltips);
  try {
    editor.removePictureResult = PLACE;
    expect(uploading()).toHaveClass(pageMutedText);
    await respond(attempt, refusal());
    await showReason();
    expect(screen.getByRole("alert")).toHaveClass(pageFailedText);
    expect(retryButton()).toHaveAttribute("data-palette", "page");
  } finally {
    view.unmount();
    dispose();
  }
});

test("P8d: on the new issue page the line of a lost answer has the page's colour", async () => {
  const { attempt, dispose, view } = await start(ISSUE, NoTooltips);
  try {
    await respond(attempt, refusal("already made", 409, "KEY_COMMITTED"));
    await view.settled();
    expect(screen.getByTestId("landed-without-answer")).toHaveClass(pageMutedText);
  } finally {
    view.unmount();
    dispose();
  }
});

test("P8c: a reader who leaves after a stopped upload leaves no pending node", async () => {
  jest.useFakeTimers();
  const { address, attempt, dispose, editor, view } = await start();
  try {
    await stopUpload(attempt, view.queryClient);
    expect(retryButton()).toBeInTheDocument();
    expect(editor.removedPictures).toEqual([]);
    view.unmount();
    expect(editor.removedPictures).toEqual([address]);
  } finally {
    view.unmount();
    attempt.answer(refusal("try again", 503));
    dispose();
    realClock();
  }
});

test("P9c: KEY_COMMITTED removes the pending node and says why no reference was added", async () => {
  const { address, attempt, dispose, editor, route, view } = await start();
  try {
    await respond(attempt, refusal("already made", 409, "KEY_COMMITTED"));
    await view.settled();
    expect(editor.removedPictures).toEqual([address]);
    expect(editor.resolvedPictures).toEqual([]);
    const status = screen.getByRole("status");
    expect(status).toHaveTextContent("The upload of shot.png was made");
    expect(status).toHaveTextContent("Its reference was not added to the document.");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(retryButton()).toBeNull();
    expect(route.attempts).toHaveLength(1);
  } finally {
    view.unmount();
    dispose();
  }
});

test("P11: a refusal after the reader deleted the pending node shows no Retry", async () => {
  const { address, attempt, dispose, editor, view } = await start();
  try {
    await respond(attempt, refusal());
    await showReason();
    expect(editor.removedPictures).toEqual([address]);
    expect(editor.resolvedPictures).toEqual([]);
    expect(editor.insertedPictures).toEqual([]);
    expect(retryButton()).toBeNull();
  } finally {
    view.unmount();
    dispose();
  }
});

test("P17: with two files of the same name, Retry sends only the refused one under a new key", async () => {
  const route = uploadRoute();
  const fake = await fakeEditor();
  const view = renderInsertions(fake.handle);
  try {
    const a = png("file A");
    const b = png("file B");
    const aPicture = pending(a);
    const bPicture = pending(b, 2);
    fake.receive([
      { file: a, picture: aPicture },
      { file: b, picture: bPicture },
    ]);
    const requests = [await route.at(0), await route.at(1)];
    const firstA = requests.find(({ bytes }) => bytes === "file A");
    const firstB = requests.find(({ bytes }) => bytes === "file B");
    if (firstA === undefined || firstB === undefined) throw new Error("expected both files");
    expect(firstA.key).not.toBe(firstB.key);
    await respond(firstB, artifactAnswer("shot-png", 1));
    await onRealTurns(() => fake.editor.resolvedPictures.length === 1, "file B to settle");
    fake.editor.removePictureResult = PLACE;
    fake.editor.insertPictureResult = true;
    await respond(firstA, refusal());
    await showReason();
    expect(fake.editor.resolvedPictures).toEqual([
      [bPicture.address, stored("shot.png", "shot-png", 1)],
    ]);
    expect(fake.editor.removedPictures).toEqual([aPicture.address]);
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    const again = await route.at(2);
    expect(fake.editor.insertedPictures).toEqual([[PLACE, aPicture]]);
    expect(again).toMatchObject({ bytes: firstA.bytes, name: firstA.name });
    expect(again.key).not.toBe(firstA.key);
    await respond(again, artifactAnswer("shot-png", 2));
    await view.settled();
    expect(fake.editor.resolvedPictures).toEqual([
      [bPicture.address, stored("shot.png", "shot-png", 1)],
      [aPicture.address, stored()],
    ]);
    expect(retryButton()).toBeNull();
    expect(route.attempts).toHaveLength(3);
  } finally {
    view.unmount();
    fake.dispose();
  }
});

test.each([
  ["paper.pdf", "application/pdf"],
  ["drawing.svg", "image/svg+xml"],
  ["unknown", ""],
])("P18: %s resolves to a bare project reference", async (name, type) => {
  const route = uploadRoute();
  const fake = await fakeEditor();
  const view = renderInsertions(fake.handle, PROJECT);
  try {
    const file = new File(["not a picture"], name, { type });
    const picture = pending(file);
    fake.receive([{ file, picture }]);
    const request = await route.at(0);
    expect(request).toMatchObject({ name, path: "/api/v2/projects/CORE/artifacts" });
    await respond(request, artifactAnswer("file"));
    await view.settled();
    expect(fake.editor.resolvedPictures).toEqual([
      [picture.address, "dispatch://CORE/artifact/file"],
    ]);
  } finally {
    view.unmount();
    fake.dispose();
  }
});

test("P19: a rebuilt editor on the same Yjs document settles the pending node", async () => {
  const route = uploadRoute();
  await withLiveEditors(async ({ makeEditor, paste }) => {
    const old = await makeEditor();
    const view = renderInsertions(old);
    try {
      paste(old, png());
      const request = await route.at(0);
      const pendingMarkdown = old.getMarkdown();
      expect(pendingMarkdown).toMatch(/pending-upload\\?:/);
      await old.destroy();
      view.show(undefined);
      const next = await makeEditor();
      view.show(next);
      expect(next.getMarkdown()).toBe(pendingMarkdown);
      expect(screen.getByRole("img", { name: "Uploading shot.png" })).toBeInTheDocument();
      await respond(request, artifactAnswer());
      await view.settled();
      expect(next.getMarkdown()).toContain(`catXha${stored()}t`);
      expect(next.getMarkdown()).not.toMatch(/pending-upload\\?:/);
    } finally {
      view.unmount();
    }
  });
});

test("P20: an answer between editor handles writes nothing", async () => {
  const { attempt, dispose, editor, handle, view } = await start();
  const next = await fakeEditor();
  try {
    await handle.destroy();
    view.show(undefined);
    await respond(attempt, artifactAnswer());
    await view.settled();
    view.show(next.handle);
    expect(editor.resolvedPictures).toEqual([]);
    expect(next.editor.resolvedPictures).toEqual([]);
    expect(uploading()).toBeNull();
  } finally {
    view.unmount();
    next.dispose();
    dispose();
  }
});

test.each([
  ["stored", () => artifactAnswer(), true],
  ["refused", () => refusal(), false],
] as const)(
  "P21: an upload %s after the reader left settles the node, then closes the session",
  async (_name, answer, landed) => {
    const { address, attempt, dispose, editor, view } = await start();
    const closed = openSession(view.session);
    try {
      view.unmount();
      view.session.close();
      expect(closed()).toBe(false);
      await respond(attempt, answer());
      await onRealTurns(closed, "the session to close");
      expect(editor.resolvedPictures).toEqual(landed ? [[address, stored()]] : []);
      expect(editor.removedPictures).toEqual(landed ? [] : [address]);
    } finally {
      view.unmount();
      dispose();
    }
  }
);

test("P21: a reader who leaves before the landed upload is drawn leaves no session held", async () => {
  const { attempt, dispose, handle, view } = await start();
  const closed = openSession(view.session);
  const landed = Promise.withResolvers<void>();
  handle.resolvePendingPicture = () => {
    landed.resolve();
    return true;
  };
  try {
    await act(async () => {
      attempt.answer(artifactAnswer());
      await landed.promise;
      expect(uploading()).toBeInTheDocument();
      view.unmount();
      view.session.close();
    });
    expect(closed()).toBe(true);
  } finally {
    view.unmount();
    dispose();
  }
});

test("P21: a page that React hid and drew again offers Retry, and holds the session once as the reader leaves", async () => {
  const { attempt, dispose, editor, handle, route, view } = await start();
  const closed = openSession(view.session);
  try {
    editor.removePictureResult = PLACE;
    editor.insertPictureResult = true;
    view.show(handle, true, "first", true);
    view.show(handle);
    await respond(attempt, refusal());
    await showReason();
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    const retried = await route.at(1);
    view.unmount();
    view.session.close();
    expect(closed()).toBe(false);
    await respond(retried, artifactAnswer());
    await onRealTurns(closed, "the session to close");
  } finally {
    view.unmount();
    dispose();
  }
});

test("P21: a reader switches documents before landing", async () => {
  const { attempt, dispose, editor, handle, route, view } = await start();
  const next = await fakeEditor();
  try {
    await handle.destroy();
    view.show(next.handle, true, "another document of CORE-1");
    await respond(attempt, artifactAnswer());
    await view.settled();
    expect(editor.insertHost).toBeNull();
    expect(next.editor.removedPictures).toEqual([]);
    expect(next.editor.resolvedPictures).toEqual([]);
    expect(route.attempts).toHaveLength(1);
  } finally {
    view.unmount();
    next.dispose();
    dispose();
  }
});

test("P23: when the issue closes before a refusal, its reason shows without Retry", async () => {
  const { address, attempt, dispose, editor, handle, view } = await start();
  try {
    editor.removePictureResult = PLACE;
    handle.setAccess("comment");
    view.show(handle, false);
    expect(editor.insertHost).toBeNull();
    await respond(attempt, refusal(CLOSED, 409, "ISSUE_CLOSED"));
    await showReason(CLOSED);
    expect(editor.removedPictures).toEqual([address]);
    expect(retryButton()).toBeNull();
  } finally {
    view.unmount();
    dispose();
  }
});

test("P24: when the issue closes before a 201, the pending picture stays", async () => {
  quietConsoleError();
  const route = uploadRoute();
  await withLiveEditors(async ({ makeEditor, paste }) => {
    const editor = await makeEditor();
    const view = renderInsertions(editor);
    try {
      paste(editor, png());
      const request = await route.at(0);
      const pendingMarkdown = editor.getMarkdown();
      editor.setAccess("comment");
      view.show(editor, false);
      await respond(request, artifactAnswer());
      await view.settled();
      expect(pendingMarkdown).toMatch(/pending-upload\\?:/);
      expect(editor.getMarkdown()).toBe(pendingMarkdown);
      expect(uploading()).toBeNull();
    } finally {
      view.unmount();
    }
  });
});
