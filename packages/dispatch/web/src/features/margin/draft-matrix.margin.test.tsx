/**
 * The draft matrix, margin thread row.
 *
 * Every composer host is held to one rule (`useKeptDrafts`): the reader's own move with the
 * composer's own control takes the draft with it, and a move of the host's carries nothing: the
 * text stays with the address it was written for, and is there when the reader comes back to it. A
 * refused or stopped send's note stays at its own address. A margin thread's reply has no other
 * composer for its own controls to carry the draft to, so its Cancel reply and Escape end the reply
 * and keep the draft for the thread, which the closed card says (`keptReply`); an anchored
 * composer's Close asks `Discard draft?` first, and only Discard drops what the reader wrote. Each
 * cell writes a draft in one state, typed and never sent, refused by Dispatch, or stopped by the
 * reader, makes one move, and asserts where the text ends.
 *
 * Host: the issue's margin (`Margin`, `useMarginSheet`, `CommentsTab`): a thread's reply in the
 * desktop list, where opening one thread closes the other, and in the phone's full-screen thread
 * view, which Back leaves and which the new issue page's Details (`DetailsDrawer`) draws only
 * while it is open; and the margin's own anchored compose, the one composer of the six hosts that
 * draws Close.
 *
 * A host move that takes the composer off the screen is checked on return alone, where the field
 * holds the draft with its refusal or stopped note; a host move that keeps the same composer on
 * screen at another address is checked on return too and, while away, for a line on screen that
 * says the earlier text is kept and names its comment's author or words.
 *
 * | Move                                         | typed  | refused | stopped |
 * | -------------------------------------------- | ------ | ------- | ------- |
 * | Back, then back (phone thread view) (off)    | cell   | cell    | cell    |
 * | Details closed, reopened (thread view) (off) | cell   | cell    | cell    |
 * | Another thread opened, then back (off)       | cell   | cell    | cell    |
 * | Document left, then back (the compose) (off) | cell   | cell    | cell    |
 * | Compose on another document, then back (off) | cell   | cell    | cell    |
 * | Host moves it over a refusal (elsewhere)     | no (1) | no (1)  | no (1)  |
 * | Thread collapsed by the host                 | no (2) | no (2)  | no (2)  |
 * | Cancel reply                                 | cell   | cell    | cell    |
 * | Escape in the field                          | cell   | cell    | cell    |
 * | Close, then Discard draft? (the compose)     | cell   | cell    | cell    |
 * | A newer compose's offer, then Close          | cell   | cell    | cell    |
 * | A newer compose's offer, then Escape         | cell   | cell    | cell    |
 * | A newer suggestion's offer, issue closed     | cell   | cell    | cell    |
 * | A newer compose's offer, lapse and sign-in   | cell   | cell    | cell    |
 * | A typed suggestion, its issue closed         | cell   | -       | -       |
 * | A typed ask, its issue closed                | cell   | -       | -       |
 * | A newer compose, same quote, closed empty    | cell   | -       | -       |
 * | Agents pick                                  | no (3) | no (3)  | no (3)  |
 * | Typed while elsewhere, then unmounted        | -      | no (1)  | -       |
 * | Hidden by the host, mounted                  | no (4) | no (4)  | no (4)  |
 * | The margin not drawn, then drawn again       | no (5) | no (5)  | no (5)  |
 * | The thread list not drawn, then drawn again  | no (6) | no (6)  | no (6)  |
 * | The document's threads change                | no (7) | no (7)  | no (7)  |
 * | A thread's replies ordered the other way     | no (8) | no (8)  | no (8)  |
 * | The page reloaded, then back (off)           | cell   | cell    | cell    |
 * | The page reloaded, then back (the compose)   | cell   | cell    | cell    |
 * | The page reloaded, then back (issue closed)  | -      | -       | cell    |
 *
 * (off) marks a host move that takes the composer off the screen: Back hides the thread view, a
 * closed Details on a phone draws none (`MarginSheet`'s `phoneThread`), opening another thread
 * collapses this one and unmounts its reply, and leaving the document takes the margin to
 * another document's composes. Every host move of this row is one, so none
 * needs a line while away. Opening a compose on another document does what leaving does: the
 * margin holds one open compose per document (`composeForMark` replaces only the compose on its
 * own document), so the first document's compose stays open for it and comes back with its text
 * and its note, and that text never fills a compose at another quote: the next compose on the
 * first document, at another selection, starts without it.
 *
 * A newer compose on the document is the host's move for the one before it, and offers that
 * compose's draft beside its own empty field (`offered` in `useKeptDrafts`): typed, handed back by
 * a refusal, or the send the reader stopped, set aside (`marginComposeKeptKey`), which
 * `MarginComposerSlot` hands the newer compose to offer (`stoppedAside`). The offer rows end that
 * newer compose with the draft in front of the reader. Close and Escape ask `Discard draft?` over
 * it as over typed text, and Discard drops it with the field's draft, so a compose opened after
 * offers nothing. A suggestion or ask compose ends when its issue closes, which refuses both, but
 * one that offers a draft stays, the draft beside it, until the reader drops it. A sign-in after a
 * lapse draws the shell, and the margin's provider, again over the same
 * stores, so no compose is open: the send the reader stopped goes back under its compose's name
 * and shows on its document, at its words, with its note, and a typed draft, or a refused one
 * whose refusal went as the newer compose opened, is drawn on its document too, in a line saying
 * it is kept for its words, with its text (`MarginKeptDrafts`). So is what the reader typed in a
 * suggestion or ask compose that offered nothing when its issue closed and ended it; a refused or
 * stopped one is a send its compose still holds, which keeps that compose drawn.
 *
 * A newer compose at the very words of the one before it offers nothing beside its empty field,
 * since the draft is kept for the words it shows. Only a closed issue's document allows it: a
 * selection there names its words by quote and which reading of it the reader selected
 * (`quoteAnchor`), where on an open issue the selection bar writes each compose a new mark. The
 * earlier compose keeps what the reader wrote in it for those words as it goes, after the newer
 * one has opened, so that draft is the earlier compose's: the newer one's Close, with nothing in
 * its field and nothing offered, asks nothing and drops none of it (`keepAway` in
 * `useKeptDrafts`). The next compose at those words opens on it, and only that compose's Discard
 * drops it.
 *
 * The reload rows end the whole page, as any reload does (`endAsAReload`), and load it again over
 * the same tab: a new query client and write store over the tab's `sessionStorage`, with the
 * reader signed in as before. They are the lifetimes the census finds (`lifetime.ts`) of a
 * thread's reply and of the margin's compose, which no page the reload loads has open: the margin
 * draws what it held on its document as it arrives there, as after a lapse. A closed issue's
 * document takes no mark, so a compose there names its words by quote and which reading of it
 * the reader selected (`quoteAnchor`), and the send the reader stopped there is kept with that
 * anchor: the closed issue's reload row is that stopped send, back in its compose at its words.
 *
 * On a phone the margin is a panel over the document (`MarginSheet`'s compact sheet), which the
 * reader opens and closes and the margin opens for each compose it shows, and a thread opens
 * full-screen over it. The compose's moves there are rows of their own, each checked on return
 * for the panel open on the compose, with its text and its note, and nothing opened by hand:
 *
 * | Phone move (the margin's compose)              | typed | refused | stopped |
 * | ---------------------------------------------- | ----- | ------- | ------- |
 * | Panel closed, document left, then back (off)   | cell  | cell    | cell    |
 * | Compose on another document, then back (off)   | cell  | cell    | cell    |
 * | A thread opened over it, then Back (hidden)    | cell  | cell    | cell    |
 *
 * (hidden) marks a host move that keeps the compose mounted but out of sight.
 *
 * The numbered reasons - the moves this host cannot make; the moves, the forms and the address
 * prop the composer census found that the rows above do not make; and the move it found above the
 * margin, in the shell - are `REASONS` in `draft-matrix.margin.coverage.ts`, which holds each
 * census item this file answers for to a test above or to one of them.
 */
import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { type MutationKey, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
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
import { api } from "../../api/client";
import type { IssueDetails } from "../../api/types";
import type { ComposerAnchor, ComposerKind } from "../conversation/composer-model";
import type { SentRequest } from "../conversation/send-request";
import { DetailsDrawerShell } from "../issue-page/details-drawer-fixture";
import { type MarginFill, useFillMarginSlot, useMarginDrawer } from "../issue-page/margin-slot";
import { briefIssue } from "../issue-page/view-reads-fixtures";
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

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const HOST = "margin thread";

/** Another issue, whose spec is another document: going there leaves CORE-1's spec. */
const secondIssue: IssueDetails = {
  ...issue,
  artifacts: [{ ...specArtifact, id: "artifact-2", issue_key: "CORE-2" }],
  key: "CORE-2",
  number: 2,
  primary_artifact_id: "artifact-2",
  title: "Second issue",
};

/** The words the margin's compose is anchored to, as the selection bar hands them over. */
const MARK_ANCHOR = {
  artifact: specArtifact.id,
  mark_id: "m-9",
  placement: { blockId: "b-1", prefix: "The quick brown fox ", readings: 1, suffix: "." },
  quote: "jumps over the lazy dog",
};

/** Words of CORE-2's spec, where the reader opens a compose while away from CORE-1's. */
const SECOND_DOCUMENT_ANCHOR = {
  artifact: "artifact-2",
  mark_id: "m-20",
  placement: { blockId: "b-1", prefix: "The second ", readings: 1, suffix: "." },
  quote: "spec of another issue",
};

/** Other words of CORE-1's spec, where the reader opens the next compose back there. */
const ANOTHER_ANCHOR = {
  artifact: specArtifact.id,
  mark_id: "m-10",
  placement: { blockId: "b-1", prefix: "The ", readings: 1, suffix: " fox jumps" },
  quote: "quick brown",
};

/** `MARK_ANCHOR`'s words once CORE-1 is closed: its document takes no mark then, so the compose
 *  names them by their quote and which reading of it the reader selected (`quoteAnchor`). */
const QUOTE_ANCHOR = { artifact: specArtifact.id, occurrence: 0, quote: MARK_ANCHOR.quote };

/** CORE-1, closed. */
const closedIssue: IssueDetails = { ...issue, closed_at: "2026-09-21T00:00:00Z" };

/** A send of `BODY` from the margin: thread A's reply, or the compose on `MARK_ANCHOR`. */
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

/** The documents each issue's page registers: CORE-1's spec, and CORE-2's. */
const ROUTE_DOCUMENTS = {
  first: stubDocumentBridge(specArtifact.id),
  second: stubDocumentBridge("artifact-2"),
};

/** The selection bar's Comment on `MARK_ANCHOR`, on a press, on its words by quote once CORE-1 is
 *  closed (`QUOTE_ANCHOR`), and on the other words the cells compose on: CORE-2's, and others of
 *  CORE-1's; its Suggest and Ask open a suggestion and an ask on `MARK_ANCHOR`, and its Suggest on
 *  the other words of CORE-1's a suggestion there. */
function ComposeOnMark(): ReactNode {
  const { composeForMark } = useMargin();
  const composeOn = (anchor: ComposerAnchor, kind: ComposerKind = "comment") => {
    void composeForMark({ anchor, kind }).catch(() => {});
  };
  return (
    <>
      <button onClick={() => composeOn(MARK_ANCHOR)} type="button">
        Compose on the selection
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

/** The reader's way off CORE-1's spec and back, as a link to another issue takes them. */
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

/** The new issue page's fill of the margin's slot, at its plainest: the margin's own content. */
const marginContent: MarginFill = (content) => content;

/** What the new issue page's root does for Details beside the words `DetailsDrawerShell`
 *  registers: it fills the margin's slot, so the margin's tabs and cards are drawn in Details. */
function FillDetails(): null {
  useFillMarginSlot(marginContent);
  return null;
}

/** The reader's own control that opens Details, as the new page's Details control does. */
function OpenDetails(): ReactNode {
  const drawer = useMarginDrawer();
  return (
    <button onClick={() => drawer?.setOpen(true, "reader")} type="button">
      Open Details
    </button>
  );
}

/** CORE-1's page as `marginPage` draws it, with the margin as the new issue page's Details
 *  (`DetailsDrawerShell`): closed on the load, filled with the margin's own content, and opened
 *  by the reader's control drawn beside `children`. */
function detailsPage(queryClient: QueryClient, children: ReactNode): ReactNode {
  return (
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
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
  /** Takes the page away and draws it again over the same query client and stores, as a sign-in
   *  after a lapse draws the shell (`AuthGate`), and with it the margin's provider. */
  readonly redraw: () => void;
  /** Ends the page as a reload does and loads it again over the same tab, signed in as the same
   *  reader, with a new query client (`endAsAReload`, `signedInAsReader`). */
  readonly reload: () => Promise<void>;
  readonly restore: () => void;
  readonly user: UserEvent;
}

/** Waits for a card of the margin's: a phone that arrives at a held reply opens its thread in
 *  place of the list, so any card will do. */
async function marginDrawn(): Promise<void> {
  await waitFor(() =>
    expect(document.querySelector('[data-testid^="margin-comment-"]')).not.toBe(null)
  );
}

/**
 * The margin of CORE-1's spec over threads A and B, at a phone width or above it. Every comment
 * the margin writes is refused, so a send pressed here comes back refused; `stopped`, when given,
 * is sent through the held-send store under its name before the margin is drawn and stopped once
 * late, as the reader's Stop trying does, so the margin arrives showing it. `documents` says which
 * document stays registered: CORE-1's spec on every route, or the route's own. With `signedIn`
 * the page is signed in as the reader, as a reload row's is, so the tab keeps what it sends.
 * `first` is CORE-1 as each page load reads it. `host` is where the margin is drawn: on its own
 * (`marginPage`), or as the new issue page's Details (`detailsPage`), closed on the load.
 */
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
    client.setQueryData(["issue", issue.key], first);
    client.setQueryData(["issue", issue.key, "brief"], briefIssue(first));
    client.setQueryData(["issue", secondIssue.key], secondIssue);
    client.setQueryData(["issue", secondIssue.key, "brief"], briefIssue(secondIssue));
    client.setQueryData(["asks", secondIssue.key], []);
    client.setQueryData(["comments", secondIssue.key], []);
    return signedIn ? signedInAsReader(client) : client;
  };
  let queryClient = newClient();
  // Each issue's reads answer what the cache was seeded with, should anything read them again.
  const reads = [
    spyOn(api, "getIssue").mockImplementation(async (key) =>
      key === secondIssue.key ? secondIssue : first
    ),
    spyOn(api, "listComments").mockImplementation(async (key) =>
      key === secondIssue.key ? [] : [threadA, threadB]
    ),
    spyOn(api, "getIssueBrief").mockImplementation(async (key) =>
      briefIssue(key === secondIssue.key ? secondIssue : first)
    ),
  ];
  const createComment = spyOn(api, "createComment");
  let view: RenderResult | undefined;
  let restoreViewport: (() => void) | undefined;
  const restore = () => {
    try {
      view?.unmount();
    } finally {
      try {
        restoreViewport?.();
      } finally {
        try {
          createComment.mockRestore();
        } finally {
          for (const read of reads) read.mockRestore();
        }
      }
    }
  };
  try {
    if (stopped !== undefined) {
      await stopSend(queryClient, stopped.key, stopped.request, [createComment]);
    }
    createComment.mockRejectedValue(REFUSAL);
    restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
    const drawPage = host === "details" ? detailsPage : marginPage;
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
        </>
      );
    view = render(tree(queryClient));
    await marginDrawn();
    return {
      createComment,
      get queryClient() {
        return queryClient;
      },
      redraw: () => {
        view?.unmount();
        view = render(tree(queryClient));
      },
      reload: async () => {
        endAsAReload(() => view?.unmount());
        queryClient = newClient();
        view = render(tree(queryClient));
        await marginDrawn();
      },
      restore,
      user,
    };
  } catch (error) {
    restore();
    throw error;
  }
}

/** Writes `BODY` in the reply field of `place` and, for a refused draft, sends it. */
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

/** Thread A open in the desktop list with `BODY` in its reply, in the state `held` names. A
 *  stopped reply is the one `openMargin` seeded, whose thread the margin opens on arrival. */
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

/** Thread A in the phone's thread view with `BODY` in its reply. Answers the thread view. */
async function holdInPhoneThreadA(page: Page, held: Held): Promise<HTMLElement> {
  if (held === "stopped") {
    // Coming to a document whose thread holds a reply opens that thread.
    const dialog = await screen.findByRole("dialog", { name: "Thread" });
    expect(noteIn(dialog)).toBe("stopped");
    return dialog;
  }
  await openMarginThread(page.user, threadA.id);
  const dialog = await screen.findByRole("dialog", { name: "Thread" });
  await writeReply(page, dialog, held);
  return dialog;
}

/** Thread A in the phone's thread view in Details with `BODY` in its reply. Details is closed on
 *  the load, so the reader opens it before tapping the card; a stopped reply's thread the margin
 *  opens on arrival, and Details with it (`Margin`'s picked card). Answers the thread view. */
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

// A phone thread's Back is the host's move and takes the reply off the screen: the reply is held
// for its thread, and opening the thread again brings it back with its note.
for (const held of HELD) {
  test(`${HOST} · Back, then back (phone thread view) · ${held}`, async () => {
    const page = await openMargin(true, stoppedReply(held));
    try {
      const dialog = await holdInPhoneThreadA(page, held);
      await page.user.click(within(dialog).getByRole("button", { name: "Back" }));
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBe(null));
      // The thread view a tap on the card opens, or the card itself where the list shows it
      // open already.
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

// On the new issue page the margin is Details, and on a phone a thread opens full-screen inside
// it. The reader's Close of Details is the host's move for the reply: a closed Details draws no
// thread view (`MarginSheet`'s `phoneThread`), so the reply unmounts, while its thread stays
// selected and the reply's draft stays under its send name. Opening Details again draws the
// thread view, and the reply holds its text and its note.
for (const held of HELD) {
  test(`${HOST} · phone · Details closed, then reopened (phone thread view) · ${held}`, async () => {
    const page = await openMargin(true, stoppedReply(held), "spec", false, issue, "details");
    try {
      const thread = await holdInDetailsThreadA(page, held);
      const reply = replyField(thread);
      const details = screen.getByRole("dialog", { name: "Details" });
      await page.user.click(within(details).getByRole("button", { name: "Close" }));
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

// Opening another thread in the desktop list closes this one and unmounts its reply: the host's
// move. The reply is held for thread A, and opening A again brings it back with its note.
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

// Cancel reply and Escape in the field are the reader's own, and a margin reply has no other
// composer to take its draft to: the reply ends, the draft is kept for the thread with its note,
// the closed card says so, and opening the thread brings it back.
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

/** The margin's compose, which the selection bar opened or the margin showed on arrival. */
const composeForm = () => screen.getByRole("textbox", { name: "Comment" }).closest("form");

const stoppedCompose = (held: Held) =>
  held === "stopped"
    ? { key: marginComposeSendKey(specArtifact.id), request: request("compose") }
    : undefined;

/** The margin's compose on `MARK_ANCHOR` with `BODY` in it, in the state `held` names; a stopped
 *  compose is the one `openMargin` seeded, which the margin shows on arrival. Answers its form. */
async function holdInCompose(page: Page, held: Held): Promise<HTMLElement> {
  if (held !== "stopped") {
    await page.user.click(screen.getByRole("button", { name: "Compose on the selection" }));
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

// Leaving the document is the host's move, and the compose is off the screen while the reader is
// on another issue. The margin keeps an unsent compose open for its document (`composes`, one per
// document), and a sent one is the held-send store's; coming back to the document shows either
// again (`revealCompose` in `useMarginSheet`), its draft in the field with its note.
for (const held of HELD) {
  test(`${HOST} · document left, then back (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(false, stoppedCompose(held));
    try {
      await holdInCompose(page, held);
      await page.user.click(screen.getByRole("button", { name: "Open second issue" }));
      await waitFor(() => expect(screen.queryByTestId(`margin-comment-${threadA.id}`)).toBe(null));
      await page.user.click(screen.getByRole("button", { name: "Back to the first issue" }));
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      // The compose the margin shows on arrival, waited for until the row's deadline (setup.ts's
      // budget); none on screen by then reads as absent.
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

/** Each compose on screen: the words it is anchored to, its field's text, and its note. */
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

/** The margin's one compose on screen: the words it is anchored to, its field's text, and its
 *  note. Two composes on screen at once fail the query, as they should: the margin draws one. */
function composeShown(): { note: Held | "none"; quote: string; text: string } {
  const field = screen.queryByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  const form = field?.closest("form") ?? null;
  return {
    note: form === null ? "none" : noteIn(form),
    quote: form?.querySelector("blockquote")?.textContent ?? "",
    text: field === null ? "(no compose)" : field.value,
  };
}

/** The compose a cell expects back: at its own words, `MARK_ANCHOR`'s, with the text and the note
 *  it had. */
const backAtItsWords = (held: Held) => ({ ...expectedBack(held), quote: MARK_ANCHOR.quote });

/** Whether a line the reader can see holds `BODY`, the draft written for `MARK_ANCHOR`'s words,
 *  and says it is kept there. A status inside something hidden is no role the query finds. */
function keptLineHoldingTheDraft(): boolean {
  return screen.queryAllByRole("status").some((line) => {
    const text = line.textContent ?? "";
    return /\bkept\b/.test(text) && text.includes(MARK_ANCHOR.quote) && text.includes(BODY);
  });
}

/** Where the reader finds the draft a line keeps for `MARK_ANCHOR`'s words (`MarginKeptDrafts`):
 *  the place a cell expects a draft no send holds once no compose holds it. */
const IN_A_KEPT_LINE = { found: "in a line saying it is kept for its words" } as const;

/**
 * Where the reader finds, on CORE-1's spec, the draft written for `MARK_ANCHOR`'s words once no
 * compose the reader opened holds it: the compose holding its text, with that compose's words
 * and note; else a line saying it is kept for those words that shows its text (`IN_A_KEPT_LINE`);
 * else nowhere. Read once the margin has arrived on the document, which its card list says by no
 * longer being `aria-busy`: by then the arrival (`useMarginSheet`), the only code that brings a
 * compose back with nothing the reader pressed, has shown the compose it brings back, so a kept
 * line drawn before that compose cannot be read in its place. Then waits, until the row's
 * deadline (setup.ts's budget), for either place to hold the text: past the arrival each is where
 * the draft stays, since a kept line is drawn only while no compose is, and the draft of a
 * compose that ends with no arrival after it (its issue's closing) reaches its line a commit
 * after the compose goes. Neither by then reads as nowhere.
 */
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

/** Where `foundBack` should find the draft when the send that holds it, if any, shows `note`: a
 *  refused or stopped send in its compose at its words, with its note, and a draft no send holds
 *  in a line saying it is kept for those words. */
const foundAs = (note: Held | "none") =>
  note === "none"
    ? IN_A_KEPT_LINE
    : { found: "in a compose", note, quote: MARK_ANCHOR.quote, text: BODY };

// A compose opened on another document is the host's move for the first one, which carries
// nothing. The margin holds one open compose per document (`composeForMark` replaces only the
// compose on its own document), so the first stays open for CORE-1's spec and, back there, shows
// again at its words with its text and its note; and that text never fills a compose at another
// quote, so the next compose the reader opens on CORE-1's spec, at other words, starts without it.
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
      // The compose the margin shows on arrival, waited for until the row's deadline (setup.ts's
      // budget); none on screen by then reads as absent, and fails here, on its own diff, before
      // the next selection is pressed.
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

// The margin's compose is anchored, so it draws Close, which asks over a draft not sent - typed,
// or handed back by a refusal or a stop - and only Discard drops it, its note with it.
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
      // A role's name given as a string is matched whole, so this is not `Discard draft`.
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

/** Whether a line on screen offers `BODY`, the draft written for `MARK_ANCHOR`'s words, beside a
 *  newer compose, whatever kind it names. A status inside something hidden is no role the query
 *  finds. */
function offeredOnScreen(): boolean {
  return screen.queryAllByRole("status").some((line) => {
    const text = line.textContent ?? "";
    return text.includes(`for other words: “${MARK_ANCHOR.quote}”`) && text.includes(BODY);
  });
}

/** The margin's compose on `MARK_ANCHOR` with `BODY` in it, in the state `held` names, and then a
 *  newer compose on the same document at `ANOTHER_ANCHOR`, opened by the button named `press`,
 *  which offers that draft beside its own empty field. Answers the newer compose's form. */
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

// A newer compose on the document offers the earlier compose's draft beside its own empty field:
// typed, handed back by a refusal, or the send the reader stopped, set aside. Close and Escape end
// the newer compose with that draft in front of the reader, so they ask as they do over typed
// text, and only Discard drops it, its offer with it: a compose opened after offers nothing.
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
        // A role's name given as a string is matched whole, so this is not `Discard my draft`. A
        // compose that closed at once has no prompt to answer.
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

// A closed issue refuses a suggestion and an ask, so a compose of either kind ends when its issue
// closes (`useMarginSheet`). One that offers an earlier draft keeps the offer in front of the
// reader: the compose stays, the draft beside it, until the reader drops it.
for (const held of HELD) {
  test(`${HOST} · a suggestion compose offering an earlier draft, then its issue closed (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(false, stoppedCompose(held));
    try {
      await offerInNewerCompose(page, held, "Suggest on another selection");
      act(() => {
        page.queryClient.setQueryData(["issue", issue.key], {
          ...issue,
          closed_at: "2026-09-21T00:00:00Z",
        });
      });
      // A closed issue's compose draws no kind switch, whether it stays or ends.
      await waitFor(() => expect(screen.queryByRole("group", { name: "Kind" })).toBe(null));
      expect({ offered: offeredOnScreen() }).toEqual({ offered: true });
    } finally {
      page.restore();
    }
  });
}

// A sign-in after the session lapsed draws the shell again (`AuthGate`), and with it the margin's
// provider, over the same query client and stores: no compose is open any more. The send the
// reader stopped, set aside for a newer compose, goes back under its own compose's name, so the
// margin shows it on its document, at its words, with its note, as it did before the newer
// compose took its place. A typed draft, and a refused one, whose refusal went as the newer
// compose opened, are kept for their words with no send to hold them: the margin draws such a
// draft on its document as it arrives there, in a line saying it is kept for its words, with its
// text.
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

// A suggestion or an ask compose that offers nothing ends when its issue closes, since a closed
// issue refuses both (`useMarginSheet`), and what the reader typed in it is kept for its words.
// No compose holds it then, so the margin draws it on its document, in a line saying it is kept
// for its words, with its text.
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
        page.queryClient.setQueryData(["issue", issue.key], {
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

/** What a phone reader finds of the margin's compose: whether the review panel is open, and the
 *  compose's words, text and note. On a phone the margin is a panel over the document
 *  (`MarginSheet`'s compact sheet), and while it is closed the stylesheet hides what is in it.
 *  That stylesheet is not loaded here, so a compose in a closed panel is still in the document,
 *  and only the panel's being open puts the compose in front of the reader. Waits until the
 *  row's deadline (setup.ts's budget) for the panel the margin opens on arrival; none open by
 *  then reads as closed. */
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

/** The compose a phone row expects back: the panel open on it, at its own words, with the text
 *  and the note it had. */
const backOnPhone = (held: Held) => ({ ...backAtItsWords(held), panel: "open" });

// On a phone the review panel covers the document, so the reader closes it to follow a link to
// another issue. Leaving the document is the host's move and carries nothing; coming back to it
// shows its compose again (`revealCompose` in `useMarginSheet`), and on a phone that opens the
// panel on the Comments tab (`openCompactSheet`): the reader finds the compose, its text and its
// note without opening anything.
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

// A compose opened on another document opens the panel for that document, so the panel the reader
// comes back to is closed for this one until the margin shows the compose again. The first
// document's compose stays open for it (`composeForMark` replaces only the compose on its own
// document), and coming back opens the panel on it with its text and its note.
for (const held of HELD) {
  test(`${HOST} · phone · a compose opened on another document, then back (the margin's compose) · ${held}`, async () => {
    const page = await openMargin(true, stoppedCompose(held), "route");
    try {
      await holdInCompose(page, held);
      await page.user.click(screen.getByRole("button", { name: "Open second issue" }));
      await waitFor(() => expect(screen.queryByTestId(`margin-comment-${threadA.id}`)).toBe(null));
      await page.user.click(screen.getByRole("button", { name: "Compose on the second document" }));
      await screen.findByText(SECOND_DOCUMENT_ANCHOR.quote);
      await page.user.click(screen.getByRole("button", { name: "Back to the first issue" }));
      await screen.findByTestId(`margin-comment-${threadA.id}`);
      expect(await composeOnPhone()).toEqual(backOnPhone(held));
    } finally {
      page.restore();
    }
  });
}

// On a phone a thread opens full-screen over the panel and hides the compose under it, mounted
// (`MarginSheet`'s `covered`). That is the host's move: the compose keeps its text and its note,
// and the thread's Back shows it again in the panel.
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

// A reload ends the whole page and loads it again over the same tab (`endAsAReload`), with the
// reader signed in as before. Thread A, opened again, holds the reply the reader wrote in it,
// with its note; the margin opens a thread whose reply is held as it arrives.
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

// The same reload over the margin's compose. The page it loads has no compose open, so the margin
// draws what the compose held on its document as it arrives there: a refused or stopped send in
// its compose at its words with its note, and a typed draft in a line saying it is kept for its
// words, with its text.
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

// The same reload over a compose on a closed issue's document, whose words are a quote and its
// reading (`QUOTE_ANCHOR`). The send the reader stopped there is kept with that anchor, and the
// margin draws it in its compose at its words, with its note, as it arrives on the document.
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

// On a closed issue's document the selection bar's Comment on the same words opens a newer
// compose at the very address of the one before it (`QUOTE_ANCHOR`): the host's move, which
// carries nothing, so the newer compose opens empty and offers nothing, and the earlier compose
// keeps its text for those words as it goes. Closing that empty compose asks nothing and is no
// Discard of the earlier text: the next compose at those words opens on it, exactly as written,
// and only that compose's own Discard drops it, so the compose after that starts empty.
test(`unsent work: ${HOST} · a newer compose at the same words closed empty, then a compose there again (the margin's compose, its issue closed) · typed`, async () => {
  const page = await openMargin(false, undefined, "spec", false, closedIssue);
  /** Presses the selection bar's Comment on `QUOTE_ANCHOR` and answers the compose's field. */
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
    // The newer compose is a composer of its own (`MarginSheet` keys it by its compose), whose
    // field is another element than the earlier compose's.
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
    // The compose that opened on the earlier text drops it only by the reader's Discard.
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
