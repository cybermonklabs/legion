import { beforeEach, expect, spyOn, test } from "bun:test";
import type { ArtifactBlock, ArtifactText } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { noAnswer } from "../../__tests__/kept-page";
import { answerRequests } from "../../__tests__/network";
import {
  artifact,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { ApiError, api } from "../../api/client";
import { artifactBlocksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { DocumentPane } from "../inbox/PaneDocument";
import { liveTextQueryOptions } from "./live-text";

const OLD_TEXT = "The text before the rebuild";
const NEW_TEXT = "The text of the rebuild";
const FALLBACK = "The question alone";
const { queryKey } = liveTextQueryOptions(artifact.id);

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

function textRead(markdown: string): ArtifactText {
  return { markdown, token: `sha256:${markdown}`, unsettled: false, version: 1 };
}

const unloadable = () =>
  new ApiError(409, {
    code: "DOCUMENT_UNLOADABLE",
    error: "the document's stored history cannot load",
  });

function blocks(id: string): ArtifactBlock[] {
  return [
    {
      from: 0,
      id,
      references: { asks: 0, comments: 0 },
      to: 1,
      token: `sha256:${id}`,
      type: "paragraph",
    },
  ];
}

function BlocksInAnotherView(): ReactNode {
  const read = useQuery(artifactBlocksQuery(artifact.id)).data ?? [];
  return <output aria-label="Blocks in another view">{read.map(({ id }) => id).join(" ")}</output>;
}

const focusWindow = () =>
  act(async () => {
    window.dispatchEvent(new Event("focus"));
  });

function openPlace(inPane: boolean) {
  const seed = { text: OLD_TEXT };
  const server = { read: async (): Promise<ArtifactText> => textRead(OLD_TEXT) };
  const getText = spyOn(api, "getArtifactText").mockImplementation(() => server.read());
  const getBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue(blocks("rebuilt-block"));
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(artifactBlocksQuery(artifact.id).queryKey, blocks("old-block"));
  const fake = fakeDocumentRuntime(seed);
  return {
    client,
    fake,
    getText,
    readTextAgain: () =>
      act(async () => {
        void client.invalidateQueries({ exact: true, queryKey });
      }),
    render: () =>
      renderProofDocument({
        fake,
        queryClient: client,
        wrapPage: (page) => (
          <>
            {inPane ? (
              <DocumentPane
                anchoredThread={undefined}
                artifactId={artifact.id}
                blockId="budget"
                fallback={<p>{FALLBACK}</p>}
                issueKey={null}
                item="ask-1"
                loadingName={artifact.name}
              />
            ) : (
              page
            )}
            <BlocksInAnotherView />
          </>
        ),
      }),
    restore: () => {
      client.clear();
      getBlocks.mockRestore();
      getText.mockRestore();
    },
    seed,
    server,
  };
}

const PROMPTED_PAGE = "a page that shows its prompt";
const OPENING_PAGE = "a page that is still opening";
const CLOSED_PANE = "an Inbox pane whose connection the server closed";
const LOST_PANE = "an Inbox pane that lost the document it showed";
const REFUSED_PANE = "an Inbox pane that was refused the document while it held an older text";
const UNANSWERED_PANE = "an Inbox pane that lost the document while its text got no answer";
const PANES = [CLOSED_PANE, LOST_PANE, REFUSED_PANE, UNANSWERED_PANE];
const BEFORE = "before that read fails";
const AFTER = "after that read failed";

test.each(
  [PROMPTED_PAGE, OPENING_PAGE, ...PANES].flatMap((place) =>
    [BEFORE, AFTER].map((focus) => [place, focus] as const)
  )
)(
  "%s shows the rebuilt text when a read from before the rebuild is out and the window gets the focus %s",
  async (place, focus) => {
    const old = Promise.withResolvers<ArtifactText>();
    const transport = Promise.withResolvers<void>();
    const opened = openPlace(PANES.includes(place));
    const { client, fake, seed, server } = opened;
    const failure = place === UNANSWERED_PANE ? noAnswer : unloadable;
    if (place === PROMPTED_PAGE) server.read = () => Promise.reject(unloadable());
    if (place === REFUSED_PANE) {
      client.setQueryData(queryKey, textRead(OLD_TEXT));
      server.read = () => Promise.reject(unloadable());
    }
    if (place === OPENING_PAGE) {
      server.read = () => old.promise;
      const { loadTransport } = fake.runtime;
      fake.runtime = {
        ...fake.runtime,
        loadTransport: () => transport.promise.then(() => loadTransport()),
      };
    }
    const page = opened.render();
    try {
      if (place === PROMPTED_PAGE) {
        await screen.findByRole("button", { name: "Rebuild this document" });
      } else if (place === REFUSED_PANE) {
        await screen.findByText(FALLBACK);
      } else if (place !== OPENING_PAGE) {
        await page.sync();
        await waitFor(() => expect(page.view.container).toHaveTextContent(OLD_TEXT));
      }
      if (place === LOST_PANE || place === UNANSWERED_PANE) {
        server.read = () => Promise.reject(failure());
        await act(async () => page.refuse());
        await screen.findByText(FALLBACK);
      }
      if (place !== OPENING_PAGE) {
        server.read = () => old.promise;
        await opened.readTextAgain();
      }
      expect(client.getQueryState(queryKey)?.fetchStatus, "the old read is out").toBe("fetching");
      const otherView = screen.getByLabelText("Blocks in another view");
      expect(otherView).toHaveTextContent("old-block");

      seed.text = NEW_TEXT;
      server.read = async () => textRead(NEW_TEXT);
      const connections = page.connections.length;
      if (place === CLOSED_PANE) {
        await act(async () => page.refuse());
        await waitFor(() => expect(page.connections[0]?.destroyed).toBe(true));
        await afterFrameAndTasks();
      }

      if (focus === BEFORE) await focusWindow();
      await act(async () => {
        old.reject(failure());
      });
      await afterFrameAndTasks();
      if (focus === AFTER) await focusWindow();
      if (place === OPENING_PAGE) {
        await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("success"));
        await act(async () => transport.resolve());
      }

      await waitFor(() => expect(page.connections).toHaveLength(connections + 1));
      act(() => fake.sync());
      await waitFor(() => expect(page.view.container).toHaveTextContent(NEW_TEXT));
      expect(page.view.container).not.toHaveTextContent(OLD_TEXT);
      await waitFor(() => expect(otherView).toHaveTextContent("rebuilt-block"));

      if (PANES.includes(place)) {
        server.read = () => Promise.reject(noAnswer());
        await opened.readTextAgain();
        await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("error"));
        await afterFrameAndTasks();
        expect(page.view.container).toHaveTextContent(NEW_TEXT);
      }
    } finally {
      page.view.unmount();
      opened.restore();
    }
  }
);

test("a page that the server closed after a rebuild shows the rebuilt text with no focus where a read from before the rebuild is still out", async () => {
  const old = Promise.withResolvers<ArtifactText>();
  const opened = openPlace(false);
  const opening = spyOn(opened.fake.runtime, "loadTransport");
  const page = opened.render();
  try {
    await page.sync();
    await waitFor(() => expect(page.view.container).toHaveTextContent(OLD_TEXT));
    opened.server.read = () => old.promise;
    await opened.readTextAgain();
    expect(opened.client.getQueryState(queryKey)?.fetchStatus, "the old read is out").toBe(
      "fetching"
    );
    opened.seed.text = NEW_TEXT;
    opened.server.read = async () => textRead(NEW_TEXT);

    const opens = opening.mock.calls.length;
    await act(async () => page.refuse());
    await waitFor(() => expect(opening.mock.calls.length).toBeGreaterThan(opens));
    await act(async () => old.reject(unloadable()));

    await waitFor(() => expect(page.connections).toHaveLength(2));
    act(() => opened.fake.sync());
    await waitFor(() => expect(page.view.container).toHaveTextContent(NEW_TEXT));
    expect(page.view.container).not.toHaveTextContent(OLD_TEXT);
    await waitFor(() =>
      expect(screen.getByLabelText("Blocks in another view")).toHaveTextContent("rebuilt-block")
    );
  } finally {
    page.view.unmount();
    opened.restore();
  }
});

test.each([
  ["the rebuilt text is new", [], undefined, NEW_TEXT, "rebuilt-block"],
  [
    "the page read the rebuilt text before the close",
    [NEW_TEXT],
    undefined,
    NEW_TEXT,
    "rebuilt-block",
  ],
  [
    "the rebuild undid the text that the page read",
    [NEW_TEXT],
    undefined,
    OLD_TEXT,
    "rebuilt-block",
  ],
  [
    "the page read that undone text too",
    [NEW_TEXT, OLD_TEXT],
    undefined,
    OLD_TEXT,
    "rebuilt-block",
  ],
  ["the read of the undone text was still out", [], NEW_TEXT, OLD_TEXT, "rebuilt-block"],
  ["the text stayed as the page opened it", [OLD_TEXT], undefined, OLD_TEXT, "old-block"],
])(
  "a page that the server closed after a rebuild reads the document's blocks again only where its text changed since it opened: %s",
  async (_where, readBefore, readOut, rebuilt, shown) => {
    const out = Promise.withResolvers<ArtifactText>();
    const opened = openPlace(false);
    const opening = spyOn(opened.fake.runtime, "loadTransport");
    const page = opened.render();
    try {
      await page.sync();
      await waitFor(() => expect(page.view.container).toHaveTextContent(OLD_TEXT));
      const otherView = screen.getByLabelText("Blocks in another view");
      expect(otherView).toHaveTextContent("old-block");
      for (const text of readBefore) {
        const reads = opened.getText.mock.calls.length;
        opened.server.read = async () => textRead(text);
        await opened.readTextAgain();
        await waitFor(() => {
          expect(opened.getText.mock.calls.length).toBeGreaterThan(reads);
          expect(opened.client.getQueryState(queryKey)?.fetchStatus).toBe("idle");
          expect(opened.client.getQueryData(queryKey)?.markdown).toBe(text);
        });
        expect(otherView).toHaveTextContent("old-block");
      }
      if (readOut !== undefined) {
        opened.server.read = () => out.promise;
        await opened.readTextAgain();
        expect(opened.client.getQueryState(queryKey)?.fetchStatus, "a read is out").toBe(
          "fetching"
        );
      }
      opened.seed.text = rebuilt;
      opened.server.read = async () => textRead(rebuilt);

      const opens = opening.mock.calls.length;
      await act(async () => page.refuse());
      if (readOut !== undefined) {
        await waitFor(() => expect(opening.mock.calls.length).toBeGreaterThan(opens));
        await act(async () => out.resolve(textRead(readOut)));
      }

      await waitFor(() => expect(page.connections).toHaveLength(2));
      act(() => opened.fake.sync());
      await waitFor(() => expect(page.view.container).toHaveTextContent(rebuilt));
      await waitFor(() => expect(otherView).toHaveTextContent(shown));
      await afterFrameAndTasks();
      expect(otherView).toHaveTextContent(shown);
    } finally {
      page.view.unmount();
      opened.restore();
    }
  }
);

test("a focus that comes while a page's text read is out starts no second read where that read succeeds", async () => {
  const opened = openPlace(false);
  const page = opened.render();
  try {
    await page.sync();
    await waitFor(() => expect(page.view.container).toHaveTextContent(OLD_TEXT));
    const out = Promise.withResolvers<ArtifactText>();
    opened.server.read = () => out.promise;
    await opened.readTextAgain();
    const reads = opened.getText.mock.calls.length;

    await focusWindow();
    await act(async () => out.resolve(textRead(OLD_TEXT)));
    await afterFrameAndTasks();
    await focusWindow();
    await afterFrameAndTasks();

    expect(opened.getText).toHaveBeenCalledTimes(reads);
    expect(page.connections).toHaveLength(1);
  } finally {
    page.view.unmount();
    opened.restore();
  }
});
