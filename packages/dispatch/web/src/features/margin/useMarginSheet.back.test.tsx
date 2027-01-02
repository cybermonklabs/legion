import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Comment } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { STOPPED_NOTES } from "../../__tests__/draft-matrix-fixture";
import { heldDraftWords, stopReplySend } from "../../__tests__/stop-late-write";
import { ApiError, api } from "../../api/client";
import { issueCommentsKey, issueQuery } from "../../api/queries";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { Margin } from "./Margin";
import { MarginProvider, marginReplySendKey } from "./margin-context";
import { comment, issue, PHONE_WIDTH, stubViewport } from "./margin-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const refusedText = "Couldn't send — the server is down";

const stoppedText = STOPPED_NOTES.comment;

function phoneMargin(queryClient: QueryClient): () => void {
  queryClient.setQueryData(issueQuery(issue.key, true).queryKey, issue);
  queryClient.setQueryData(["inbox"], []);
  queryClient.setQueryData(["asks", issue.key], []);
  queryClient.setQueryData(
    ["asks", issue.key, "document", issue.primary_artifact_id, "include-open"],
    []
  );
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueCommentsKey(issue.key), [comment]);
  const restoreViewport = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter
      initialEntries={[buildIssuePath({ key: issue.key, kind: "artifact", slug: "spec" })]}
    >
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return () => {
    view.unmount();
    restoreViewport();
  };
}

async function openThread(user: UserEvent): Promise<HTMLElement> {
  const card = await screen.findByTestId(`margin-comment-${comment.id}`);
  await user.click(within(card).getByRole("button", { expanded: false }));
  return screen.findByRole("dialog", { name: "Thread" });
}

async function returnToThread(user: UserEvent): Promise<HTMLElement> {
  const card = await screen.findByTestId(`margin-comment-${comment.id}`);
  return card.getAttribute("aria-expanded") === "true" ? card : openThread(user);
}

const threadReply = {
  actor: comment.author,
  excerpt: "",
  id: comment.id,
  parentKind: "comment",
} as const;

for (const held of ["typed", "refused", "stopped"] as const) {
  test(`on a phone, a margin thread's reply ${heldDraftWords[held]} comes back in its thread after Back`, async () => {
    const user = userEvent.setup();
    const queryClient = new QueryClient({
      defaultOptions: {
        mutations: { retry: false },
        queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
      },
    });
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
    );
    const body = `Reply ${heldDraftWords[held]}, then Back`;
    if (held === "stopped") {
      await stopReplySend(
        queryClient,
        createComment,
        marginReplySendKey(comment.id),
        body,
        threadReply
      );
    }
    const restore = phoneMargin(queryClient);

    try {
      let dialog: HTMLElement;
      if (held === "stopped") {
        dialog = await screen.findByRole("dialog", { name: "Thread" });
        expect(within(dialog).getByText(stoppedText)).toBeTruthy();
      } else {
        dialog = await openThread(user);
        const field = within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
        await user.click(field);
        await user.paste(body);
        if (held === "refused") {
          await user.click(within(dialog).getByRole("button", { name: "Send" }));
          await within(dialog).findByText(refusedText);
        }
      }
      const sent = createComment.mock.calls.length;
      await user.click(within(dialog).getByRole("button", { name: "Back" }));
      expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();

      const place = await returnToThread(user);
      expect({
        refusal: within(place).queryByText(refusedText) !== null,
        stopped: within(place).queryByText(stoppedText) !== null,
        text: within(place).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
      }).toEqual({ refusal: held === "refused", stopped: held === "stopped", text: body });
      expect(createComment).toHaveBeenCalledTimes(sent);
    } finally {
      restore();
      createComment.mockRestore();
    }
  });
}

test("on a phone, Back is held while its thread's reply is out, and keeps the focus until it can close", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const sent = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValue(sent.promise);
  const restore = phoneMargin(queryClient);

  try {
    const dialog = await openThread(user);
    await user.click(within(dialog).getByRole("textbox", { name: "Reply" }));
    await user.paste("Reply still on its way");
    await user.click(within(dialog).getByRole("button", { name: "Send" }));
    expect(createComment).toHaveBeenCalledTimes(1);

    const back = within(dialog).getByRole<HTMLButtonElement>("button", { name: "Back" });
    expect({
      busy: back.getAttribute("aria-busy"),
      disabled: back.disabled,
      held: back.getAttribute("aria-disabled"),
    }).toEqual({ busy: "true", disabled: false, held: "true" });
    act(() => back.focus());
    await user.keyboard("{Enter}");
    await user.click(back);
    expect(dialog).toBeInTheDocument();
    expect(back).toHaveFocus();

    await act(async () =>
      sent.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }))
    );
    await within(dialog).findByText(refusedText);
    await waitFor(() => expect(back).not.toHaveAttribute("aria-disabled"));
    expect(back).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog", { name: "Thread" })).not.toBeInTheDocument();
  } finally {
    restore();
    createComment.mockRestore();
  }
});
