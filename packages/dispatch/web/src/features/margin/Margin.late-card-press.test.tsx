import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { commentThreadPage } from "../../__tests__/comment-fixture";
import { nextFrame } from "../../__tests__/frames";
import { api } from "../../api/client";
import { issueDocumentAsksQuery } from "../../api/queries";
import type { Comment } from "../../api/types";
import { DetailsControl } from "../issue-page/DetailsControl";
import { holdUnseenWindow } from "../issue-page/details-drawer-fixture";
import { useDrawerPage } from "../issue-page/drawer-page";
import { useMarginDrawerState } from "../issue-page/margin-drawer-state";
import { type MarginFill, MarginSlotProvider, useFillMarginSlot } from "../issue-page/margin-slot";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { Margin } from "./Margin";
import { MarginProvider } from "./margin-context";
import {
  comment,
  issue,
  markedCommentPath,
  OVERLAY_WIDTH,
  specArtifact,
  stubViewport,
} from "./margin-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const passThrough: MarginFill = (content) => content;

function PageRoot(): null {
  useDrawerPage(issue);
  useFillMarginSlot(passThrough);
  return null;
}

function Host(): ReactNode {
  const drawer = useMarginDrawerState(useLocation().pathname.split("/")[2]);
  return (
    <MarginProvider>
      <MarginSlotProvider drawer={drawer} drawsSlot>
        <button type="button">Elsewhere</button>
        <DetailsControl variant="quiet" />
        <PageRoot />
        <Margin />
      </MarginSlotProvider>
    </MarginProvider>
  );
}

function lateCardClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const artifact = { ...specArtifact, issue_key: null, primary: false };
  client.setQueryData(["issue", issue.key], issue);
  client.setQueryData(["issue", issue.key, "full"], issue);
  client.setQueryData(["inbox"], []);
  client.setQueryData(["asks", issue.key], []);
  client.setQueryData(issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey, []);
  client.setQueryData(["user-state"], {});
  client.setQueryData(["artifact-ref", `${artifact.project}/${artifact.slug}`], artifact);
  client.setQueryData(["artifact", artifact.id, "asks"], []);
  return client;
}

const ROWS = [
  { open: true, press: "just after the late card opened Details" },
  { open: false, press: "once the late card's open was seen" },
  { open: false, press: "after another act of the reader" },
  { open: true, press: "before the late card" },
  { open: true, press: "never" },
] as const;

for (const { open, press } of ROWS) {
  test(`at 1024 px the Details control pressed ${press} leaves Details ${open ? "open" : "shut"}`, async () => {
    const user = userEvent.setup();
    const read = Promise.withResolvers<Comment[]>();
    const listComments = spyOn(api, "listCommentThreads").mockImplementation(async () =>
      commentThreadPage(await read.promise)
    );
    const unseenWindow = holdUnseenWindow();
    const restoreViewport = stubViewport(OVERLAY_WIDTH);
    const view = render(
      <MemoryRouter initialEntries={[markedCommentPath(comment.id)]}>
        <QueryClientProvider client={lateCardClient()}>
          <Host />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await waitFor(() => expect(listComments).toHaveBeenCalled());
      const control = screen.getByTestId("issue-details-control");
      const shell = screen.getByTestId("desktop-margin-shell");
      expect(control, "Details was open before the card's read").toHaveAttribute(
        "aria-expanded",
        "false"
      );
      if (press === "before the late card") await user.click(control);
      await act(async () => read.resolve([comment]));
      await screen.findByTestId(`margin-comment-${comment.id}`);
      await waitFor(() =>
        expect(control, "the late card left Details shut").toHaveAttribute("aria-expanded", "true")
      );
      expect(unseenWindow.armed(), "the windows the late card's open started").toBe(
        press === "before the late card" ? 0 : 1
      );
      if (press === "once the late card's open was seen") unseenWindow.end();
      if (press === "after another act of the reader") {
        await user.click(screen.getByRole("button", { name: "Elsewhere" }));
      }
      if (press !== "before the late card" && press !== "never") await user.click(control);
      for (let frame = 0; frame < 4; frame += 1) await act(() => nextFrame());
      expect(shell.hidden, `a press ${press} left Details ${open ? "shut" : "open"}`).toBe(!open);
      expect(control).toHaveAttribute("aria-expanded", String(open));
    } finally {
      read.resolve([comment]);
      view.unmount();
      restoreViewport();
      unseenWindow.mockRestore();
      listComments.mockRestore();
    }
  });
}
