import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClientProvider, useQueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import { testBoardMoveView } from "../../__tests__/board-move-view";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { displayTree } from "../../__tests__/display-trees";
import { memoryFiles } from "../../__tests__/kept-sends-harness";
import { signedInClient } from "../../__tests__/reloaded-write";
import { ApiError, api } from "../../api/client";
import { projectIssuesQueryKey } from "../../api/queries";
import type { Issue, IssueSummary } from "../../api/types";
import { endPressOnLeaving, takeFocusOfReplaced } from "../../components/focus-place";
import { useArtifactUpload, useDraftUpload } from "../artifacts/ArtifactUpload";
import { type ChangeInput } from "../decision-card/change-anchor";
import { useChangeSend } from "../decision-card/useChangeSend";
import { startIssue } from "../issue/issue-drafts-fixture";
import { ParentStatusDialog } from "../issue/parent-status/ParentStatusDialog";
import { useParentStatusMove } from "../issue/parent-status/useParentStatusMove";
import { type IssueUpdateInput, useIssueDrafts } from "../issue/useIssueDrafts";
import { useCommentActionQueue } from "../margin/useCommentActionQueue";
import { useBoardMoves } from "../project/board-moves";
import { useKeyedWrite } from "./useKeyedWrite";
import { plainWrite, Writes } from "./write-store";

interface Sent {
  readonly answer: PromiseWithResolvers<unknown>;
  readonly path: string;
}

interface Place {
  readonly control: string;
  readonly draw: () => ReactNode;
  readonly keys?: string;
  readonly prepare?: (user: UserEvent) => Promise<void>;
  readonly waitsFor: () => Promise<void>;
}

const WORDS = "Use the file store.";
const spec = new File(["The plan."], "plan.md", { type: "text/markdown" });

let sent: Sent[] = [];
let read = Promise.withResolvers<unknown>();
let spies: Mock<(...args: never[]) => unknown>[] = [];

beforeEach(() => {
  sent = [];
  read = Promise.withResolvers();
  const answersRead = (() => read.promise) as never;
  spies = [
    spyOn(api, "send").mockImplementation(((request: { path: string }, bounds: never) => {
      (bounds as { sent?: (sent: unknown) => void }).sent?.(request);
      const answer = Promise.withResolvers<unknown>();
      sent.push({ answer, path: request.path });
      return answer.promise;
    }) as never),
    spyOn(api, "ownerArtifactText").mockImplementation(answersRead),
    spyOn(api, "getArtifactText").mockImplementation(answersRead),
  ] as never;
});

afterEach(() => {
  for (const spy of spies) spy.mockRestore();
  window.sessionStorage.clear();
});

async function sends(count: number): Promise<void> {
  await waitFor(() => expect(sent.length).toBeGreaterThanOrEqual(count));
}

async function answer(at: number, value: unknown = {}): Promise<void> {
  await sends(at + 1);
  sent[at]?.answer.resolve(value);
  await afterFrameAndTasks();
}

function useSave() {
  return useKeyedWrite({
    inline: true,
    label: () => "Saved",
    method: "PATCH",
    write: (path: string, bounds) => api.send({ body: {}, method: "PATCH", path }, bounds),
  });
}

function Fields(): ReactNode {
  const update = useKeyedWrite<Issue, IssueUpdateInput>({
    inline: true,
    label: () => "Saved",
    method: "PATCH",
    onSettled: (_landed, error) => drafts.onIssueSettled(error),
    onSuccess: (next, input) => drafts.onIssueSuccess(next ?? startIssue, input),
    write: (body, bounds) => api.send({ body, method: "PATCH", path: "/issue" }, bounds),
  });
  const drafts = useIssueDrafts(startIssue, update);
  return (
    <>
      <input
        aria-label="Title"
        onChange={(event) => drafts.writeTitle(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Enter") drafts.requestTitleSubmit();
        }}
        value={drafts.title}
      />
      <input
        aria-label="Route"
        onChange={(event) => drafts.writeRoute(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Enter") drafts.requestRouteSubmit();
        }}
        value={drafts.route}
      />
    </>
  );
}

function Comments(): ReactNode {
  const { mutateItem } = useCommentActionQueue({});
  return ["first", "second"].map((id) => (
    <button key={id} onClick={() => mutateItem({ id, kind: "resolve" })} type="button">
      Resolve the {id}
    </button>
  ));
}

function ParentStatus(): ReactNode {
  const { move } = useParentStatusMove();
  const save = useSave();
  const patch = () => save.mutateAsync("/status");
  const close = () => void move({ key: "CORE-1", patch, refusable: true, status: "done" });
  return (
    <button onClick={close} type="button">
      Close issue
    </button>
  );
}

function DecisionChange(): ReactNode {
  const send = useKeyedWrite<unknown, ChangeInput>({
    inline: true,
    label: () => "Change sent",
    method: "POST",
    write: (body, bounds) => api.send({ body, method: "POST", path: "/comments" }, bounds),
  });
  const { sendChange } = useChangeSend({
    decision: { document: null, ref: "CORE-1", text: WORDS, text_tree: displayTree(WORDS) },
    documentId: "artifact-1",
    queryClient: useQueryClient(),
    quote: WORDS,
    send,
  });
  return (
    <button onClick={() => sendChange?.("Measure it first.")} type="button">
      Send change
    </button>
  );
}

function CommentFile(): ReactNode {
  const { take } = useDraftUpload(() => undefined);
  return (
    <button onClick={() => take([spec], { issue: "CORE-1" })} type="button">
      Attach
    </button>
  );
}

function NewVersion(): ReactNode {
  const upload = useArtifactUpload({ issue: "CORE-1" });
  return (
    <>
      <input aria-label="File" onChange={upload.selectFile} type="file" />
      <button onClick={upload.confirm} type="button">
        Upload
      </button>
    </>
  );
}

function RefusedFile({ writes }: { writes: Writes }): ReactNode {
  return (
    <button onClick={() => writes.retry(writes.rows()[0]?.id ?? 0)} type="button">
      Send again
    </button>
  );
}

function card(key: string, children: { done: number; total: number } | null): IssueSummary {
  return {
    ...startIssue,
    created_by: null,
    key,
    progress: { children, tasks: null },
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  } as unknown as IssueSummary;
}

const cards = [card("CORE-1", { done: 0, total: 1 }), card("CORE-2", null)];

function Board(): ReactNode {
  const client = useQueryClient();
  const [view] = useState(() => {
    client.setQueryData(projectIssuesQueryKey("CORE", []), cards);
    return testBoardMoveView(client, "CORE");
  });
  const { moveCard, question } = useBoardMoves("CORE", view);
  return (
    <>
      <button onClick={() => void moveCard("CORE-1", "done", 0)} type="button">
        Close the parent
      </button>
      <button onClick={() => void moveCard("CORE-2", "in_progress", 0)} type="button">
        Start the other
      </button>
      {question === undefined ? null : <ParentStatusDialog question={question} />}
    </>
  );
}

async function press(user: UserEvent, name: string): Promise<void> {
  const control = await screen.findByRole("button", { name });
  act(() => control.focus());
  await user.keyboard("{Enter}");
}

async function readAnswers(): Promise<void> {
  read.resolve({ delete_count: 0, markdown_tree: undefined, token: "v1" });
  await afterFrameAndTasks();
}

function refusedFile(): Place {
  const keep = Promise.withResolvers<boolean>();
  const files = memoryFiles();
  let puts = 0;
  const put: typeof files.put = (...kept) => (puts++ === 0 ? files.put(...kept) : keep.promise);
  const writes = new Writes(signedInClient(), undefined, { ...files, put });
  return {
    control: "Send again",
    draw: () => <RefusedFile writes={writes} />,
    prepare: async () => {
      writes
        .run({
          detail: null,
          file: spec,
          kind: plainWrite,
          label: "Upload",
          method: "POST",
          presentation: "indicator",
          subject: "upload",
          write: (bounds) => api.send({ body: {}, method: "POST", path: "/artifacts" }, bounds),
        })
        .catch(() => undefined);
      await sends(1);
      const refusal = new ApiError(422, { code: "INVALID_MARKDOWN", error: "no such block" });
      sent[0]?.answer.reject(refusal);
      await afterFrameAndTasks();
      await waitFor(() => expect(writes.rows()[0]?.status).toBe("refused"));
    },
    waitsFor: () => {
      keep.resolve(true);
      return afterFrameAndTasks();
    },
  };
}

const PLACES: Record<string, () => Place> = {
  "a field of the issue, sent while another field's save is out": () => ({
    control: "Route",
    draw: () => <Fields />,
    keys: "role:reviewer{Enter}",
    prepare: async (user) => {
      await user.type(screen.getByLabelText("Title"), " again{Enter}");
      await sends(1);
    },
    waitsFor: () => answer(0, { ...startIssue, title: "Review the spec again" }),
  }),
  "a comment's Resolve, pressed while another comment's is out": () => ({
    control: "Resolve the second",
    draw: () => <Comments />,
    prepare: async (user) => {
      await press(user, "Resolve the first");
      await sends(1);
    },
    waitsFor: () => answer(0),
  }),
  "an issue's close, after its dry run": () => ({
    control: "Close issue",
    draw: () => <ParentStatus />,
    waitsFor: () => answer(0),
  }),
  "a decision's change, after the read of its document": () => ({
    control: "Send change",
    draw: () => <DecisionChange />,
    waitsFor: readAnswers,
  }),
  "a comment's file, after the read of the document it replaces": () => ({
    control: "Attach",
    draw: () => <CommentFile />,
    waitsFor: readAnswers,
  }),
  "a document's new version, after the read of the one it replaces": () => ({
    control: "Upload",
    draw: () => <NewVersion />,
    prepare: (user) => user.upload(screen.getByLabelText("File"), spec),
    waitsFor: readAnswers,
  }),
  "a refused file sent again, once the tab has kept it": refusedFile,
  "a card's move to Done over an open child, after its dry run": () => ({
    control: "Close the parent",
    draw: () => <Board />,
    waitsFor: () => answer(0),
  }),
  "a card's move to Done over an open child, behind another card's move": () => ({
    control: "Close the parent",
    draw: () => <Board />,
    prepare: async (user) => {
      await press(user, "Start the other");
      await sends(1);
    },
    waitsFor: async () => {
      await answer(0);
      await answer(1);
    },
  }),
};

function Failed(): ReactNode {
  return (
    <main>
      <button
        ref={(control) => {
          if (control !== null) takeFocusOfReplaced(control);
        }}
        type="button"
      >
        Retry
      </button>
    </main>
  );
}

function openPage(page: ReactNode) {
  const client = signedInClient();
  const ui = (shown: ReactNode) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>{shown}</QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(
    ui(
      <main>
        {page}
        <button type="button">Next</button>
      </main>
    )
  );
  return {
    close: () => {
      disarm();
      endPressOnLeaving();
      view.unmount();
      client.clear();
    },
    fail: () => {
      view.rerender(ui(<Failed />));
      const focused = document.activeElement;
      return focused === document.body ? "the page" : focused?.textContent;
    },
  };
}

const READERS = [
  ["hands the focus of a reader who stays to an error that takes the page's place", false, "Retry"],
  ["moves no reader who had gone on before the save began", true, "the page"],
] as const;

for (const [name, placeOf] of Object.entries(PLACES)) {
  test.each(READERS)(`${name}, %s`, async (_reader, goesOn, lands) => {
    const place = placeOf();
    const page = openPage(place.draw());
    try {
      const user = userEvent.setup();
      await place.prepare?.(user);
      const control =
        screen.queryByRole("textbox", { name: place.control }) ??
        screen.getByRole("button", { name: place.control });
      act(() => control.focus());
      await user.keyboard(place.keys ?? "{Enter}");
      await afterFrameAndTasks();
      const before = sent.length;
      if (goesOn) act(() => screen.getByRole("button", { name: "Next" }).focus());
      await afterFrameAndTasks();
      await place.waitsFor();
      await waitFor(() => expect(sent.length).toBeGreaterThan(before));
      await afterFrameAndTasks();
      await answer(sent.length - 1);
      await afterFrameAndTasks();
      expect(page.fail()).toBe(lands);
    } finally {
      page.close();
    }
  });
}

test.each([
  ["hands the focus of a reader who stays to an error that takes the Board's place", false, "Retry"],
  ["moves no reader who goes on while the card is placed", true, "the page"],
] as const)(
  "a card's move to Done, answered in the dialog of its open child, %s",
  async (_reader, goesOn, lands) => {
    const page = openPage(<Board />);
    try {
      const user = userEvent.setup();
      await press(user, "Close the parent");
      await sends(1);
      const child = { key: "CORE-3", relation: "child", status: "todo", title: "Open child" };
      sent[0]?.answer.reject(
        new ApiError(409, { code: "PARENT_STATUS_CONFLICT", error: "open", issues: [child] })
      );
      await answer(1, { changed: [] });
      await answer(2, { changed: [] });
      await press(user, "Move them with it");
      await answer(3, { changed: [], issue: { ...startIssue, status: "done" } });
      await sends(5);
      await afterFrameAndTasks();
      expect(screen.getByRole("button", { name: "Close the parent" })).toHaveFocus();
      if (goesOn) await user.tab();
      await answer(4, { ...startIssue, status: "done" });
      expect(page.fail()).toBe(lands);
    } finally {
      page.close();
    }
  }
);
