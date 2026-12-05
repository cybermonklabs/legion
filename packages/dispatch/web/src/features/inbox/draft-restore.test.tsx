/**
 * Every draft store's box takes back the draft the tab kept for a reload, putting each draft back
 * in its box.
 *
 * `DeploymentResilience.test.tsx`'s kept rows hold that a retired build leaves every draft entry
 * in the tab as it was, whichever way the page goes; that is the tab's storage alone. These rows
 * hold the other half: once the page that loads signs the same reader in, each store's entry comes
 * back in the field of the box that reads that store. `BOXES` names that box for each of
 * `STORE_NAMES`, and its first row fails, naming the store, for each store it lacks, so a store
 * added to `draft-store.ts` needs a box here before this file passes.
 *
 * Each row writes its draft through the store's own API, as the store's field would, and draws no
 * box on that page: the docked composer drawn there, its own field empty, would forget the draft
 * kept for its address as the page goes (`useKeptDrafts`). It then ends the page as a reload does
 * (`endAsAReload`): the stores modules hold forget what they hold (`DraftStore.reload`), and the
 * composers' stores go with the page's query client, so the tab's `sessionStorage` is all the next
 * load finds.
 */
import { afterEach, beforeAll, expect, test } from "bun:test";
import {
  type MutationKey,
  type QueryClient,
  QueryClientProvider,
  useQueryClient,
} from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import {
  endAsAReload,
  newQueryClient,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { answerRequests, emptyPage } from "../../__tests__/network";
import { whoAmIQuery } from "../../api/queries";
import { AgentConversationPage } from "../agent-view/AgentConversationPage";
import { type LiveViews, liveViewsOf, liveViewsSignedIn } from "../agent-view/live-views";
import type { ComposerOwner, ReplyTarget } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import { MentionComposer } from "../conversation/MentionComposer";
import { type AwayDraft, awayAddressOf, unsentDraftsOf } from "../conversation/unsent-drafts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCard } from "./AskCard";
import { setAnswerDraft } from "./answer-drafts";
import { answeredAsk, installAskCardApiMocks, thread } from "./ask-card-fixture";
import { STORE_NAMES, type StoreName } from "./draft-store";
import { setReplyDraft } from "./reply-drafts";

// The ask cards draw through the shared renderer, whose Markdown engine loads lazily, and the
// rows run in random order, so the file loads the engine before its first row, whichever it is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

/** The issue both composers write on. */
const OWNER: ComposerOwner = { issueKey: "CORE-1", kind: "issue" };

/** Bob, whose posts the composers answer: a user, whom a reply's quote names as plain text, with
 *  no read of the registry. */
const BOB = { id: "bob", kind: "user" } as const;

/** The Inbox column's standing box on a thread (`MentionComposer`'s `standing`): what the reader
 *  types there is the thread's, kept whole under the box's send name, in `unsent`. */
const STANDING_KEY: MutationKey = ["inbox-thread", "thread-1"];
const STANDING_REPLY: ReplyTarget = {
  actor: BOB,
  excerpt: "",
  id: "comment-1",
  parentKind: "comment",
};

/** The Conversation's docked composer, which keeps a draft by the address it was written at, in
 *  `away`. */
const DOCKED_KEY: MutationKey = ["conversation-composer", "CORE-1"];

/** The draft the docked composer keeps for its reply to Bob's message, holding `body`. */
function awayDraft(body: string): AwayDraft {
  return {
    draft: { body, replacement: "" },
    owner: OWNER,
    replyTo: { actor: BOB, excerpt: "Status?", id: "message-1", parentKind: "message" },
  };
}

/** The open question an answer is kept for, and the answered one a reply is kept for. */
const openAsk = answeredAsk({ answer: null, state: "open" });
const settledAsk = answeredAsk();

/** The session whose live view keeps a draft in `live` (`live-views.ts`). */
const LIVE_SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

// A live draft belongs to an open view (`LiveViews.setDraft`), so the `live` row opens the
// session's first (`LiveViews.keepOpen`). The list of open views is kept in the tab under the
// reader's login, which the preload's reset of the draft stores leaves (`resetDraftStorage`).
afterEach(() => {
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
});

/** `client`'s live views, signed in for the reader its sign-in check answered, as the shell signs
 *  them in on each load (`AuthGate`): `signedInAsReader` tells the other stores who is signed in
 *  (`draftStoresSignedIn`), and the live views take it apart (`liveViewsSignedIn`). */
function readersLiveViews(client: QueryClient): LiveViews {
  liveViewsSignedIn(client, client.getQueryData(whoAmIQuery().queryKey)?.login);
  return liveViewsOf(client);
}

/** The session's live view, as the shell mounts it for the reader once their live views are
 *  signed in, so its box takes up the draft the tab kept (`AgentRuntimeThread`). */
function ReadersLiveView(): ReactNode {
  readersLiveViews(useQueryClient());
  return <AgentConversationPage front sessionId={LIVE_SESSION} />;
}

/** A draft store's box, to this file: how a draft is written through the store's own API for the
 *  reader signed in over `client`, the box that reads it for the same key or address, and that
 *  box's field once it is drawn. */
interface KeptDraftBox {
  readonly keep: (client: QueryClient, draft: string) => void;
  readonly draw: (draft: string) => ReactNode;
  readonly field: () => Promise<HTMLTextAreaElement>;
}

const BOXES = new Map<StoreName, KeptDraftBox>([
  [
    "unsent",
    {
      draw: () => (
        <MentionComposer
          box="inbox-thread-reply"
          inline
          kind="comment"
          mutationKey={STANDING_KEY}
          onClose={() => {}}
          onSent={() => {}}
          owner={OWNER}
          replyTo={STANDING_REPLY}
          standing
        />
      ),
      field: () => screen.findByLabelText<HTMLTextAreaElement>("Reply"),
      keep: (client, draft) =>
        unsentDraftsOf(client).write(composerNameOf(STANDING_KEY), {
          body: draft,
          replacement: "",
        }),
    },
  ],
  [
    "away",
    {
      // The composer is drawn at the address the draft was kept for, as its host draws it when the
      // reader presses that message's Reply again.
      draw: (draft) => {
        const { anchor, replyTo } = awayAddressOf(awayDraft(draft));
        return (
          <MentionComposer
            anchor={anchor}
            box="conversation-composer"
            mutationKey={DOCKED_KEY}
            onClose={() => {}}
            onSent={() => {}}
            owner={OWNER}
            replyTo={replyTo}
          />
        );
      },
      field: () => screen.findByLabelText<HTMLTextAreaElement>("Comment"),
      keep: (client, draft) =>
        unsentDraftsOf(client).keepAway(composerNameOf(DOCKED_KEY), awayDraft(draft)),
    },
  ],
  [
    "answer",
    {
      draw: () => (
        <AskCard
          ask={openAsk}
          getAskThread={async () => thread(openAsk)}
          initialThread={thread(openAsk)}
        />
      ),
      field: () => screen.findByLabelText<HTMLTextAreaElement>("Your answer"),
      keep: (_client, draft) => setAnswerDraft(openAsk.id, draft),
    },
  ],
  [
    "reply",
    {
      draw: () => (
        <AskCard
          ask={settledAsk}
          getAskThread={async () => thread(settledAsk)}
          initialThread={thread(settledAsk)}
        />
      ),
      field: () => screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }),
      keep: (_client, draft) => setReplyDraft(settledAsk.id, { text: draft, writtenSettled: true }),
    },
  ],
  [
    "live",
    {
      // The session list and the reader's agent states are the shell's reads, which the unit
      // network answers empty (`network.ts`); the session's stored messages are the view's own.
      draw: () => {
        answerRequests(
          http.get("/api/v2/agents/:session/messages", () => Response.json(emptyPage))
        );
        return <ReadersLiveView />;
      },
      // The box's accessible name is its placeholder, which names the delivery mode.
      field: () => screen.findByPlaceholderText<HTMLTextAreaElement>(/delivered as/),
      keep: (client, draft) => {
        const views = readersLiveViews(client);
        views.keepOpen(LIVE_SESSION);
        views.setDraft(LIVE_SESSION, draft);
      },
    },
  ],
]);

test("every draft store has a box that this file restores a kept draft into", () => {
  expect(STORE_NAMES.filter((name) => !BOXES.has(name))).toEqual([]);
});

for (const [name, box] of BOXES) {
  test(`a kept draft of store \`${name}\` comes back in its box after a reload`, async () => {
    // Each store's draft says which store it is, so a box that read another store's entry fails.
    const draft = `Alice's kept draft of the ${name} store`;
    box.keep(signedInAsReader(newQueryClient()), draft);
    endAsAReload(cleanup);
    const client = signedInAsReader(newQueryClient());
    const view = render(
      <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
        <QueryClientProvider client={client}>{box.draw(draft)}</QueryClientProvider>
      </MemoryRouter>
    );
    try {
      expect((await box.field()).value).toBe(draft);
    } finally {
      view.unmount();
    }
  });
}
