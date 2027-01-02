import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import type { IssueDetails } from "@legion/contracts";
import { type MutationKey, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useNavigate } from "react-router-dom";
import {
  BODY,
  endAsAReload,
  expectedBack,
  HELD,
  type Held,
  heldIn,
  keptInSight,
  marginCard,
  marginClient,
  marginPage,
  noteIn,
  openMarginThread,
  REFUSAL,
  REFUSED_NOTE,
  RegisterDocument,
  RegisterRouteDocument,
  replyField,
  STOPPED_NOTES,
  signedInAsReader,
  threadA,
  threadB,
} from "../../__tests__/draft-matrix-fixture";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { ApiError, api } from "../../api/client";
import { issueCommentsKey, issueQuery } from "../../api/queries";
import type { ComposerAnchor, ComposerKind } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import type { SentRequest } from "../conversation/send-request";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { DetailsDrawerShell } from "../issue-page/details-drawer-fixture";
import { type MarginFill, useFillMarginSlot, useMarginDrawer } from "../issue-page/margin-slot";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { marginComposeSendKey, marginReplySendKey, useMargin } from "./margin-context";
import {
  DESKTOP_WIDTH,
  issue,
  PHONE_WIDTH,
  specArtifact,
  stubDocumentBridge,
  stubViewport,
} from "./margin-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const HOST = "margin thread";

const secondIssue: IssueDetails = {
  ...issue,
  artifacts: [{ ...specArtifact, id: "artifact-2", issue_key: "CORE-2" }],
  key: "CORE-2",
  number: 2,
  primary_artifact_id: "artifact-2",
  title: "Second issue",
};

const MARK_ANCHOR = {
  artifact: specArtifact.id,
  mark_id: "m-9",
  placement: { blockId: "b-1", prefix: "The quick brown fox ", readings: 1, suffix: "." },
  quote: "jumps over the lazy dog",
};

const SECOND_DOCUMENT_ANCHOR = {
  artifact: "artifact-2",
  mark_id: "m-20",
  placement: { blockId: "b-1", prefix: "The second ", readings: 1, suffix: "." },
  quote: "spec of another issue",
};

const ANOTHER_ANCHOR = {
  artifact: specArtifact.id,
  mark_id: "m-10",
  placement: { blockId: "b-1", prefix: "The ", readings: 1, suffix: " fox jumps" },
  quote: "quick brown",
};

const CELLS_ANCHOR = {
  apart: true,
  artifact: specArtifact.id,
  mark_id: "m-11",
  quote: MARK_ANCHOR.quote,
} as const;

const QUOTE_ANCHOR = { artifact: specArtifact.id, occurrence: 0, quote: MARK_ANCHOR.quote };

const closedIssue: IssueDetails = { ...issue, closed_at: "2026-09-21T00:00:00Z" };

function request(kind: "reply" | "compose"): SentRequest {
  return kind === "reply"
    ? sentRequest(BODY, {
        actor: threadA.author,
        excerpt: "",
        id: threadA.id,
        parentKind: "comment",
      })
    : sentRequest(BODY, null, { anchor: MARK_ANCHOR });
}

const ROUTE_DOCUMENTS = {
  first: stubDocumentBridge(specArtifact.id),
  second: stubDocumentBridge("artifact-2"),
};

function ComposeOnMark(): ReactNode {
  const { composeForDocument, composeForMark } = useMargin();
  const composeOn = (anchor: ComposerAnchor, kind: ComposerKind = "comment") => {
    void composeForMark({ anchor, kind }).catch(() => {});
  };
  const quoteSaved = (words: string) => {
    void composeForDocument(specArtifact.id, [words]).catch(() => {});
  };
  return (
    <>
      <button onClick={() => quoteSaved("Passage A")} type="button">
        Quote passage A of a saved version
      </button>
      <button onClick={() => quoteSaved("Passage B")} type="button">
        Quote passage B of a saved version
      </button>
      <button onClick={() => composeOn(MARK_ANCHOR)} type="button">
        Compose on the selection
      </button>
      <button onClick={() => composeOn(CELLS_ANCHOR)} type="button">
        Compose on several cells
      </button>
      <button onClick={() => composeOn(QUOTE_ANCHOR)} type="button">
        Compose on the quote
      </button>
      <button onClick={() => composeOn(MARK_ANCHOR, "suggestion")} type="button">
        Suggest on the selection
      </button>
      <button onClick={() => composeOn(MARK_ANCHOR, "ask")} type="button">
        Ask on the selection
      </button>
      <button onClick={() => composeOn(SECOND_DOCUMENT_ANCHOR)} type="button">
        Compose on the second document
      </button>
      <button onClick={() => composeOn(ANOTHER_ANCHOR)} type="button">
        Compose on another selection
      </button>
      <button onClick={() => composeOn(ANOTHER_ANCHOR, "suggestion")} type="button">
        Suggest on another selection
      </button>
    </>
  );
}

function Travel(): ReactNode {
  const navigate = useNavigate();
  return (
    <>
      <button
        onClick={() => navigate(buildIssuePath({ key: secondIssue.key, kind: "issue" }))}
        type="button"
      >
        Open second issue
      </button>
      <button
        onClick={() => navigate(buildIssuePath({ key: issue.key, kind: "issue" }))}
        type="button"
      >
        Back to the first issue
      </button>
    </>
  );
}

const marginContent: MarginFill = (content) => content;

function FillDetails(): null {
  useFillMarginSlot(marginContent);
  return null;
}

function OpenDetails(): ReactNode {
  const drawer = useMarginDrawer();
  return (
    <button onClick={() => drawer?.setOpen(true, "reader")} type="button">
      Open Details
    </button>
  );
}

const SPEC_ADDRESS = buildIssuePath({ key: issue.key, kind: "artifact", slug: "spec" });

function detailsPage(
  queryClient: QueryClient,
  children: ReactNode,
  at = buildIssuePath({ key: issue.key, kind: "issue" })
): ReactNode {
  return (
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={queryClient}>
        <DetailsDrawerShell>
          <FillDetails />
          <OpenDetails />
          {children}
        </DetailsDrawerShell>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

interface Page {
  readonly createComment: Mock<typeof api.createComment>;
  readonly queryClient: QueryClient;
  readonly redraw: () => void;
  readonly reload: () => Promise<void>;
  readonly restore: () => void;
  readonly user: UserEvent;
}

async function marginDrawn(): Promise<void> {
  await waitFor(() =>
    expect(document.querySelector('[data-testid^="margin-comment-"]')).not.toBe(null)
  );
}

async function openMargin(
  phone: boolean,
  stopped?: { readonly key: MutationKey; readonly request: SentRequest },
  documents: "spec" | "route" = "spec",
  signedIn = false,
  first: IssueDetails = issue,
  host: "margin" | "details" = "margin"
): Promise<Page> {
  const user = userEvent.setup();
  const newClient = () => {
    const client = marginClient([threadA, threadB]);
    client.setQueryData(issueQuery(issue.key, true).queryKey, first);
    client.setQueryData(issueQuery(secondIssue.key, true).queryKey, secondIssue);
    client.setQueryData(["asks", secondIssue.key], []);
    client.setQueryData(
      ["asks", secondIssue.key, "document", secondIssue.primary_artifact_id, "include-open"],
      []
    );
    client.setQueryData(issueCommentsKey(secondIssue.key), []);
    return signedIn ? signedInAsReader(client) : client;
  };
  let queryClient = newClient();
  const reads = [
    spyOn(api, "getIssue").mockImplementation(async (key) =>
      key === secondIssue.key ? secondIssue : first
    ),
    spyOn(api, "listComments").mockImplementation(async (key) =>
      key === secondIssue.key ? [] : [threadA, threadB]
    ),
  ];
  const createComment = spyOn(api, "createComment");
  if (stopped !== undefined) {
    await stopSend(queryClient, stopped.key, stopped.request, [createComment]);
  }
  createComment.mockRejectedValue(REFUSAL);
  const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
  const drawPage = host === "details" ? detailsPage : marginPage;
  const at = phone ? SPEC_ADDRESS : undefined;
  const tree = (client: QueryClient) =>
    drawPage(
      client,
      <>
        {documents === "spec" ? (
          <RegisterDocument />
        ) : (
          <RegisterRouteDocument {...ROUTE_DOCUMENTS} />
        )}
        <ComposeOnMark />
        <Travel />
      </>,
      at
    );
  let view = render(tree(queryClient));
  await marginDrawn();
  return {
    createComment,
    get queryClient() {
      return queryClient;
    },
    redraw: () => {
      view.unmount();
      view = render(tree(queryClient));
    },
    reload: async () => {
      endAsAReload(() => view.unmount());
      queryClient = newClient();
      view = render(tree(queryClient));
      await marginDrawn();
    },
    restore: () => {
      view.unmount();
      restoreViewport();
      createComment.mockRestore();
      for (const read of reads) read.mockRestore();
    },
    user,
  };
}

async function writeReply(page: Page, place: HTMLElement, held: Held): Promise<void> {
  const field = replyField(place);
  await page.user.click(field);
  await page.user.paste(BODY);
  if (held === "refused") {
    const form = field.closest("form");
    if (form === null) throw new Error("expected the reply form");
    await page.user.click(within(form).getByRole("button", { name: "Send" }));
    await within(place).findByText(REFUSED_NOTE);
  }
}

async function holdInCardA(page: Page, held: Held): Promise<void> {
  await waitFor(() => expect(marginCard(threadA.id)).toBeInTheDocument());
  if (marginCard(threadA.id).getAttribute("aria-expanded") !== "true") {
    await openMarginThread(page.user, threadA.id);
  }
  if (held === "stopped") {
    expect(noteIn(marginCard(threadA.id))).toBe("stopped");
    return;
  }
  await writeReply(page, marginCard(threadA.id), held);
}

async function holdInPhoneThreadA(page: Page, held: Held): Promise<HTMLElement> {
  if (held === "stopped") {
    const dialog = await screen.findByRole("dialog", { name: "Thread" });
    expect(noteIn(dialog)).toBe("stopped");
    return dialog;
  }
  await openMarginThread(page.user, threadA.id);
  const dialog = await screen.findByRole("dialog", { name: "Thread" });
  await writeReply(page, dialog, held);
  return dialog;
}

async function holdInDetailsThreadA(page: Page, held: Held): Promise<HTMLElement> {
  if (held !== "stopped") {
    await page.user.click(screen.getByRole("button", { name: "Open Details" }));
  }
  return await holdInPhoneThreadA(page, held);
}

const stoppedReply = (held: Held) =>
  held === "stopped"
    ? { key: marginReplySendKey(threadA.id), request: request("reply") }
    : undefined;

for (const held of HELD) {
  test(`${HOST} · Back, then back (phone thread view) · ${held}`, async () => {
    const page = await openMargin(true, stoppedReply(held));
    try {
      const dialog = await holdInPhoneThreadA(page, held);
      await page.user.click(within(dialog).getByRole("button", { name: "Back" }));
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBe(null));
      let place = marginCard(threadA.id);
      if (place.getAttribute("aria-expanded") !== "true") {
        await openMarginThread(page.user, threadA.id);
        place = await screen.findByRole("dialog", { name: "Thread" });
      }
      expect(heldIn(place)).toEqual(expectedBack(held));
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · phone · Details closed, then reopened (phone thread view) · ${held}`, async () => {
    const page = await openMargin(true, stoppedReply(held), "spec", false, issue, "details");
    try {
      const thread = await holdInDetailsThreadA(page, held);
      const reply = replyField(thread);
      const details = screen.getByRole("dialog", { hidden: true, name: "Details" });
      await page.user.click(within(details).getByRole("button", { hidden: true, name: "Close" }));
      await waitFor(() => expect(details.hidden).toBe(true));
      const away = reply.isConnected ? "the thread view's reply still mounted" : "unmounted";
      await page.user.click(screen.getByRole("button", { name: "Open Details" }));
      const place = await screen.findByRole("dialog", { name: "Thread" });
      expect({ away, back: heldIn(place) }).toEqual({
        away: "unmounted",
        back: expectedBack(held),
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · another thread opened, then back · ${held}`, async () => {
    const page = await openMargin(false, stoppedReply(held));
    try {
      await holdInCardA(page, held);
      await openMarginThread(page.user, threadB.id);
      const aOpen = marginCard(threadA.id).getAttribute("aria-expanded");
      await openMarginThread(page.user, threadA.id);
      expect({ aOpen, back: heldIn(marginCard(threadA.id)) }).toEqual({
        aOpen: "false",
        back: expectedBack(held),
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Cancel reply · ${held}`, async () => {
    const page = await openMargin(false, stoppedReply(held));
    try {
      await holdInCardA(page, held);
      await page.user.click(
        within(marginCard(threadA.id)).getByRole("button", { name: "Cancel reply" })
      );
      const kept = keptInSight(BODY);
      await openMarginThread(page.user, threadA.id);
      expect({ back: heldIn(marginCard(threadA.id)), kept }).toEqual({
        back: expectedBack(held),
        kept: true,
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Escape in the field · ${held}`, async () => {
    const page = await openMargin(false, stoppedReply(held));
    try {
      await holdInCardA(page, held);
      await page.user.click(replyField(marginCard(threadA.id)));
      await page.user.keyboard("{Escape}");
      const kept = keptInSight(BODY);
      await openMarginThread(page.user, threadA.id);
      expect({ back: heldIn(marginCard(threadA.id)), kept }).toEqual({
        back: expectedBack(held),
        kept: true,
      });
    } finally {
      page.restore();
    }
  });
}

const composeForm = () => screen.getByRole("textbox", { name: "Comment" }).closest("form");

const stoppedCompose = (held: Held) =>
  held === "stopped"
    ? { key: marginComposeSendKey(specArtifact.id), request: request("compose") }
    : undefined;

async function holdInCompose(
  page: Page,
  held: Held,
  press = "Compose on the selection"
): Promise<HTMLElement> {
  if (held !== "stopped") {
    await page.user.click(screen.getByRole("button", { name: press }));
    const field = await screen.findByRole("textbox", { name: "Comment" });
    await page.user.click(field);
    await page.user.paste(BODY);
    if (held === "refused") {
      const form = composeForm();
      if (form === null) throw new Error("expected the compose form");
      await page.user.click(within(form).getByRole("button", { name: "Send" }));
      await within(form).findByText(REFUSED_NOTE);
    }
  }
  const form = await waitFor(() => {
    const found = composeForm();
    if (found === null) throw new Error("expected the compose form");
    return found;
  });
  expect(noteIn(form)).toBe(held === "typed" ? "none" : held);
  return form;
}

for (const held of HELD) {
  test(`${HOST} · document left, then back (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(false, stoppedCompose(held));
    try {
      await holdInCompose(page, held);
      await page.user.click(screen.getByRole("button", { name: "Open second issue" }));
      await waitFor(() => expect(screen.queryByTestId(`margin-comment-${threadA.id}`)).toBe(null));
      await page.user.click(screen.getByRole("button", { name: "Back to the first issue" }));
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      const field = await screen
        .findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" })
        .catch(() => null);
      expect({
        note: field === null ? "none" : noteIn(field.closest("form") ?? field),
        text: field === null ? "(no compose on screen)" : field.value,
      }).toEqual(expectedBack(held));
    } finally {
      page.restore();
    }
  });
}

function composesOnScreen(): { note: Held | "none"; quote: string; text: string }[] {
  return screen.queryAllByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).map((field) => {
    const form = field.closest("form") ?? field;
    return {
      note: noteIn(form),
      quote: form.querySelector("blockquote")?.textContent ?? "",
      text: field.value,
    };
  });
}

function composeShown(): { note: Held | "none"; quote: string; text: string } {
  const field = screen.queryByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  const form = field?.closest("form") ?? null;
  return {
    note: form === null ? "none" : noteIn(form),
    quote: form?.querySelector("blockquote")?.textContent ?? "",
    text: field === null ? "(no compose)" : field.value,
  };
}

const backAtItsWords = (held: Held) => ({ ...expectedBack(held), quote: MARK_ANCHOR.quote });

function keptLineHoldingTheDraft(): boolean {
  return screen.queryAllByRole("status").some((line) => {
    const text = line.textContent ?? "";
    return /\bkept\b/.test(text) && text.includes(MARK_ANCHOR.quote) && text.includes(BODY);
  });
}

const IN_A_KEPT_LINE = { found: "in a line saying it is kept for its words" } as const;

async function foundBack(): Promise<Record<string, string>> {
  await waitFor(() =>
    expect(
      within(screen.getByTestId("margin-sheet")).getByLabelText("Margin review items")
    ).not.toHaveAttribute("aria-busy")
  );
  return await waitFor((): Record<string, string> => {
    const back = composesOnScreen().find((compose) => compose.text === BODY);
    if (back !== undefined) return { found: "in a compose", ...back };
    if (keptLineHoldingTheDraft()) return IN_A_KEPT_LINE;
    throw new Error("no compose and no kept line on screen holds the draft");
  }).catch(() => ({ found: "nowhere on screen" }));
}

const foundAs = (note: Held | "none") =>
  note === "none"
    ? IN_A_KEPT_LINE
    : { found: "in a compose", note, quote: MARK_ANCHOR.quote, text: BODY };

for (const held of HELD) {
  test(`${HOST} · a compose opened on another document, then back (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(false, stoppedCompose(held), "route");
    try {
      await holdInCompose(page, held);
      await page.user.click(screen.getByRole("button", { name: "Open second issue" }));
      await waitFor(() => expect(screen.queryByTestId(`margin-comment-${threadA.id}`)).toBe(null));
      await page.user.click(screen.getByRole("button", { name: "Compose on the second document" }));
      await screen.findByText(SECOND_DOCUMENT_ANCHOR.quote);
      await page.user.click(screen.getByRole("button", { name: "Back to the first issue" }));
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      await screen.findByRole("textbox", { name: "Comment" }).catch(() => null);
      expect(composeShown(), "the compose back at its words on CORE-1's spec").toEqual(
        backAtItsWords(held)
      );
      await page.user.click(screen.getByRole("button", { name: "Compose on another selection" }));
      await screen.findByText(ANOTHER_ANCHOR.quote);
      const elsewhere = composesOnScreen()
        .filter((compose) => compose.text === BODY && compose.quote !== MARK_ANCHOR.quote)
        .map((compose) => compose.quote)
        .join(", ");
      expect(elsewhere, "a compose at other words holding the draft").toBe("");
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Close, then Discard draft? (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(false, stoppedCompose(held));
    try {
      const form = await holdInCompose(page, held);
      await page.user.click(within(form).getByRole("button", { name: "Close" }));
      const asked = {
        prompt: within(form).queryByText("Discard draft?") !== null,
        text: within(form).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value,
      };
      await page.user.click(within(form).getByRole("button", { name: "Discard" }));
      const after = {
        compose: screen.queryAllByRole("textbox", { name: "Comment" }).length,
        refused: screen.queryAllByText(REFUSED_NOTE).length,
        stopped: screen.queryAllByText(STOPPED_NOTES.comment).length,
      };
      expect({ after, asked }).toEqual({
        after: { compose: 0, refused: 0, stopped: 0 },
        asked: { prompt: true, text: BODY },
      });
    } finally {
      page.restore();
    }
  });
}

for (const { comesBack, held, name, send } of [
  {
    comesBack: async (page: Page) => {
      await page.user.click(screen.getByRole("button", { name: "Open second issue" }));
      await waitFor(() => expect(screen.queryByTestId(`margin-comment-${threadA.id}`)).toBe(null));
      await page.user.click(screen.getByRole("button", { name: "Back to the first issue" }));
    },
    held: "typed",
    name: "document left, then back",
    send: "Send",
  },
  {
    comesBack: (page: Page) => page.reload(),
    held: "refused",
    name: "the page reloaded, then back",
    send: "Retry",
  },
] as const) {
  test(`${HOST} · ${name} (the margin's compose on several cells) · ${held}`, async () => {
    const remarkMark = spyOn(ROUTE_DOCUMENTS.first, "remarkMark").mockReturnValue({
      refused: "unplaceable",
    });
    const page = await openMargin(false, undefined, "route", true);
    try {
      await holdInCompose(page, held, "Compose on several cells");
      await comesBack(page);
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      await waitFor(() => expect(composeShown()).toEqual(backAtItsWords(held)));

      page.createComment.mockRejectedValue(
        new ApiError(409, { code: "ANCHOR_MISSING", error: "anchor mark is not in the document" })
      );
      const form = composeForm();
      if (form === null) throw new Error("expected the compose form");
      await page.user.click(within(form).getByRole("button", { name: send }));
      await waitFor(() =>
        expect(remarkMark.mock.calls).toEqual([
          [CELLS_ANCHOR.mark_id, "comment", CELLS_ANCHOR.quote, "apart"],
        ])
      );
      expect(page.createComment.mock.lastCall?.[1].anchor).toEqual({
        artifact: CELLS_ANCHOR.artifact,
        mark_id: CELLS_ANCHOR.mark_id,
      });
      expect(composeShown().text).toBe(BODY);
    } finally {
      page.restore();
      remarkMark.mockRestore();
    }
  });
}

test(`${HOST} · another selection commented on after a refused send on several cells (the margin's compose) · refused`, async () => {
  const page = await openMargin(false);
  try {
    await holdInCompose(page, "refused", "Compose on several cells");
    await page.user.click(screen.getByRole("button", { name: "Compose on another selection" }));
    await screen.findByText(ANOTHER_ANCHOR.quote);
    await waitFor(() => expect(offeredOnScreen()).toBe(true));
    const name = composerNameOf(marginComposeSendKey(specArtifact.id));
    expect(unsentDraftsOf(page.queryClient).readAway(name, null, CELLS_ANCHOR)?.anchor).toEqual(
      CELLS_ANCHOR
    );
  } finally {
    page.restore();
  }
});

function offeredOnScreen(): boolean {
  return screen.queryAllByRole("status").some((line) => {
    const text = line.textContent ?? "";
    return text.includes(`for other words: “${MARK_ANCHOR.quote}”`) && text.includes(BODY);
  });
}

async function offerInNewerCompose(
  page: Page,
  held: Held,
  press = "Compose on another selection"
): Promise<HTMLElement> {
  await holdInCompose(page, held);
  await page.user.click(screen.getByRole("button", { name: press }));
  const form = (await screen.findByText(ANOTHER_ANCHOR.quote)).closest("form");
  if (form === null) throw new Error("expected the newer compose's form");
  await waitFor(() => expect(offeredOnScreen()).toBe(true));
  return form;
}

for (const end of ["Close", "Escape"] as const) {
  for (const held of HELD) {
    test(`${HOST} · a compose offering an earlier draft, then ${end} (the margin's compose) · ${held}`, async () => {
      const page = await openMargin(false, stoppedCompose(held));
      try {
        const form = await offerInNewerCompose(page, held);
        if (end === "Close") {
          await page.user.click(within(form).getByRole("button", { name: "Close" }));
        } else {
          await page.user.click(within(form).getByRole("textbox", { name: "Comment" }));
          await page.user.keyboard("{Escape}");
        }
        const asked = {
          offered: offeredOnScreen(),
          prompt: within(form).queryByText("Discard draft?") !== null,
        };
        const discard = within(form).queryByRole("button", { name: "Discard" });
        if (discard !== null) await page.user.click(discard);
        const closed = screen.queryByText(ANOTHER_ANCHOR.quote) === null;
        await page.user.click(screen.getByRole("button", { name: "Compose on another selection" }));
        await screen.findByText(ANOTHER_ANCHOR.quote);
        expect({ after: { closed, offered: offeredOnScreen() }, asked }).toEqual({
          after: { closed: true, offered: false },
          asked: { offered: true, prompt: true },
        });
      } finally {
        page.restore();
      }
    });
  }
}

for (const held of HELD) {
  test(`${HOST} · a suggestion compose offering an earlier draft, then its issue closed (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(false, stoppedCompose(held));
    try {
      await offerInNewerCompose(page, held, "Suggest on another selection");
      act(() => {
        page.queryClient.setQueryData(issueQuery(issue.key, true).queryKey, {
          ...issue,
          closed_at: "2026-09-21T00:00:00Z",
        });
      });
      await waitFor(() => expect(screen.queryByRole("group", { name: "Kind" })).toBe(null));
      expect({ offered: offeredOnScreen() }).toEqual({ offered: true });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · a compose offering an earlier draft, then signed in again after a lapse (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(false, stoppedCompose(held));
    try {
      await offerInNewerCompose(page, held);
      page.redraw();
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      expect(await foundBack()).toEqual(foundAs(held === "stopped" ? "stopped" : "none"));
    } finally {
      page.restore();
    }
  });
}

for (const { button, field, name } of [
  { button: "Suggest on the selection", field: "Reason", name: "a suggestion" },
  { button: "Ask on the selection", field: "Question", name: "an ask" },
] as const) {
  test(`${HOST} · ${name} compose with a typed draft, then its issue closed (the margin's compose) · typed`, async () => {
    const page = await openMargin(false);
    try {
      await page.user.click(screen.getByRole("button", { name: button }));
      const box = await screen.findByRole("textbox", { name: field });
      await page.user.click(box);
      await page.user.paste(BODY);
      act(() => {
        page.queryClient.setQueryData(issueQuery(issue.key, true).queryKey, {
          ...issue,
          closed_at: "2026-09-21T00:00:00Z",
        });
      });
      await waitFor(() => expect(screen.queryByRole("textbox", { name: field })).toBe(null));
      expect(await foundBack()).toEqual(foundAs("none"));
    } finally {
      page.restore();
    }
  });
}

async function composeOnPhone(): Promise<{
  note: Held | "none";
  panel: string;
  quote: string;
  text: string;
}> {
  const panel = await screen.findByRole("dialog", { name: "Review panel" }).catch(() => null);
  return {
    ...composeShown(),
    panel: panel === null ? "closed, so the reader has to open it" : "open",
  };
}

const backOnPhone = (held: Held) => ({ ...backAtItsWords(held), panel: "open" });

for (const held of HELD) {
  test(`${HOST} · phone · panel closed, document left, then back (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(true, stoppedCompose(held));
    try {
      await holdInCompose(page, held);
      await page.user.click(screen.getByRole("button", { name: /^Close review panel/ }));
      await page.user.click(screen.getByRole("button", { name: "Open second issue" }));
      await waitFor(() => expect(screen.queryByTestId(`margin-comment-${threadA.id}`)).toBe(null));
      await page.user.click(screen.getByRole("button", { name: "Back to the first issue" }));
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      expect(await composeOnPhone()).toEqual(backOnPhone(held));
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · phone · a compose opened on another document, then back (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(true, stoppedCompose(held), "route");
    try {
      await holdInCompose(page, held);
      await page.user.click(screen.getByText("Open second issue"));
      await waitFor(() => expect(screen.queryByTestId(`margin-comment-${threadA.id}`)).toBe(null));
      await page.user.click(screen.getByRole("button", { name: "Compose on the second document" }));
      await screen.findByText(SECOND_DOCUMENT_ANCHOR.quote);
      await page.user.click(screen.getByText("Back to the first issue"));
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      expect(await composeOnPhone()).toEqual(backOnPhone(held));
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · phone · a thread opened over the compose, then Back (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(true, stoppedCompose(held));
    try {
      await holdInCompose(page, held);
      await openMarginThread(page.user, threadB.id);
      const thread = await screen.findByRole("dialog", { name: "Thread" });
      const away = screen.queryAllByRole("textbox", { name: "Comment" }).length;
      await page.user.click(within(thread).getByRole("button", { name: "Back" }));
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBe(null));
      expect({ away, back: await composeOnPhone() }).toEqual({ away: 0, back: backOnPhone(held) });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · ${held}`, async () => {
    const page = await openMargin(false, stoppedReply(held), "spec", true);
    try {
      await holdInCardA(page, held);
      await page.reload();
      await waitFor(() => expect(marginCard(threadA.id)).toBeInTheDocument());
      if (marginCard(threadA.id).getAttribute("aria-expanded") !== "true") {
        await openMarginThread(page.user, threadA.id);
      }
      expect(heldIn(marginCard(threadA.id))).toEqual(expectedBack(held));
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(false, stoppedCompose(held), "spec", true);
    try {
      await holdInCompose(page, held);
      await page.reload();
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      expect(await foundBack()).toEqual(foundAs(expectedBack(held).note));
    } finally {
      page.restore();
    }
  });
}

test(`${HOST} · the page reloaded, then back (the margin's compose, its issue closed) · stopped`, async () => {
  const page = await openMargin(
    false,
    {
      key: marginComposeSendKey(specArtifact.id),
      request: sentRequest(BODY, null, { anchor: QUOTE_ANCHOR }),
    },
    "spec",
    true,
    closedIssue
  );
  try {
    await holdInCompose(page, "stopped");
    await page.reload();
    await screen.findByTestId(`margin-comment-${threadA.id}`);
    expect(await foundBack()).toEqual(foundAs("stopped"));
  } finally {
    page.restore();
  }
});

test(`unsent work: ${HOST} · a newer compose at the same words closed empty, then a compose there again (the margin's compose, its issue closed) · typed`, async () => {
  const page = await openMargin(false, undefined, "spec", false, closedIssue);
  const composeOnQuote = async (): Promise<HTMLTextAreaElement> => {
    await page.user.click(screen.getByRole("button", { name: "Compose on the quote" }));
    return await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  };
  const formOf = (field: HTMLElement): HTMLElement => {
    const form = field.closest("form");
    if (form === null) throw new Error("expected the compose form");
    return form;
  };
  try {
    const first = await composeOnQuote();
    await page.user.click(first);
    await page.user.paste(BODY);
    const written = composeShown();
    await page.user.click(screen.getByRole("button", { name: "Compose on the quote" }));
    const newerField = await waitFor(() => {
      const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      if (field === first) throw new Error("expected the newer compose's field");
      return field;
    });
    const newer = { ...composeShown(), offered: offeredOnScreen() };
    await page.user.click(within(formOf(newerField)).getByRole("button", { name: "Close" }));
    const newerClosed = {
      composes: screen.queryAllByRole("textbox", { name: "Comment" }).length,
      prompt: screen.queryByText("Discard draft?") !== null,
    };
    const backForm = formOf(await composeOnQuote());
    const back = composeShown();
    await page.user.click(within(backForm).getByRole("button", { name: "Close" }));
    const prompt = within(backForm).queryByText("Discard draft?") !== null;
    const discard = within(backForm).queryByRole("button", { name: "Discard" });
    if (discard !== null) await page.user.click(discard);
    const afterDiscard = (await composeOnQuote()).value;
    expect({ afterDiscard, back, newer, newerClosed, prompt, written }).toEqual({
      afterDiscard: "",
      back: backAtItsWords("typed"),
      newer: { note: "none", offered: false, quote: MARK_ANCHOR.quote, text: "" },
      newerClosed: { composes: 0, prompt: false },
      prompt: true,
      written: backAtItsWords("typed"),
    });
  } finally {
    page.restore();
  }
});

const commentField = () => screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });

async function answerPassageA(page: Page): Promise<string> {
  await page.user.click(screen.getByRole("button", { name: "Quote passage A of a saved version" }));
  const field = await commentField();
  await waitFor(() => expect(field.value).toBe("> Passage A\n\n"));
  await page.user.click(field);
  await page.user.paste(BODY);
  expect(field.value).toBe(`> Passage A\n\n${BODY}`);
  return field.value;
}

test(`${HOST} · a second passage quoted from a saved version, then the page reloaded (the margin's compose) · typed`, async () => {
  const page = await openMargin(false, undefined, "spec", true);
  try {
    const answered = await answerPassageA(page);
    await page.user.click(
      screen.getByRole("button", { name: "Quote passage B of a saved version" })
    );
    const both = `${answered}\n\n> Passage B\n\n`;
    await waitFor(async () => expect((await commentField()).value).toBe(both));

    await page.reload();
    await screen.findByTestId(`margin-comment-${threadA.id}`);
    const kept = await screen.findByText(/^You wrote this draft on a saved version\./);
    expect(kept.closest('[role="status"]')?.querySelector("blockquote")?.textContent).toBe(both);

    await page.user.click(
      screen.getByRole("button", { name: "Quote passage A of a saved version" })
    );
    await waitFor(async () =>
      expect((await commentField()).value).toBe(`${both.trimEnd()}\n\n> Passage A\n\n`)
    );
  } finally {
    page.restore();
  }
});

test(`${HOST} · an answer to a saved version, then a compose on live words (the margin's compose) · typed`, async () => {
  const page = await openMargin(false);
  try {
    const answered = await answerPassageA(page);
    await page.user.click(screen.getByRole("button", { name: "Compose on the selection" }));
    await screen.findByText(MARK_ANCHOR.quote);
    await page.user.click(await screen.findByRole("button", { name: "Use my draft" }));
    expect((await commentField()).value).toBe(answered);
  } finally {
    page.restore();
  }
});

for (const { anchor, what } of [
  { anchor: MARK_ANCHOR, what: "a stopped comment on live words" },
  { anchor: undefined, what: "a stopped comment on a saved version" },
]) {
  test(`${HOST} · ${what}, then a passage quoted from a saved version takes it (the margin's compose) · stopped`, async () => {
    const page = await openMargin(false, {
      key: marginComposeSendKey(specArtifact.id),
      request: sentRequest(BODY, null, { anchor }),
    });
    try {
      await holdInCompose(page, "stopped");
      await page.user.click(
        screen.getByRole("button", { name: "Quote passage A of a saved version" })
      );
      const take = await screen.findByRole("button", { name: "Use my draft" });
      const field = await commentField();
      await waitFor(() => expect(field.value).toBe("> Passage A\n\n"));
      expect(field.readOnly).toBe(true);

      await page.user.click(take);
      await waitFor(() =>
        expect({
          offered: screen.queryByRole("button", { name: "Use my draft" }) !== null,
          readOnly: field.readOnly,
          text: field.value,
        }).toEqual({ offered: false, readOnly: false, text: `${BODY}\n\n> Passage A\n\n` })
      );
    } finally {
      page.restore();
    }
  });
}
