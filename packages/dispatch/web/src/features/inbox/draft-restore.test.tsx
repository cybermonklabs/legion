import { afterEach, beforeAll, expect, test } from "bun:test";
import {
  type MutationKey,
  type QueryClient,
  QueryClientProvider,
  useQueryClient,
} from "@tanstack/react-query";
import { cleanup, render, screen, within } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import {
  endAsAReload,
  newQueryClient,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../__tests__/network";
import { whoAmIQuery } from "../../api/queries";
import type { DraftStoreName } from "../../contributions/ids.generated";
import { AgentConversationPage } from "../agent-view/AgentConversationPage";
import { type LiveViews, liveViewsOf, liveViewsSignedIn } from "../agent-view/live-views";
import type { ComposerOwner, ReplyTarget } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import { MentionComposer } from "../conversation/MentionComposer";
import { type AwayDraft, awayAddressOf, unsentDraftsOf } from "../conversation/unsent-drafts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { StoreName } from "../writes/draft-store";
import { AskCard } from "./AskCard";
import { setAnswerDraft } from "./answer-drafts";
import { answeredAsk, installAskCardApiMocks, thread } from "./ask-card-fixture";
import { setReplyDraft } from "./reply-drafts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

const OWNER: ComposerOwner = { issueKey: "CORE-1", kind: "issue" };

const BOB = { id: "bob", kind: "user" } as const;

const STANDING_KEY: MutationKey = ["inbox-thread", "thread-1"];
const STANDING_REPLY: ReplyTarget = {
  actor: BOB,
  excerpt: "",
  id: "comment-1",
  parentKind: "comment",
};

const DOCKED_KEY: MutationKey = ["conversation-composer", "CORE-1"];

function awayDraft(body: string): AwayDraft {
  return {
    draft: { body, replacement: "" },
    owner: OWNER,
    replyTo: { actor: BOB, excerpt: "Status?", id: "message-1", parentKind: "message" },
  };
}

const openAsk = answeredAsk({ answer: null, state: "open" });
const settledAsk = answeredAsk();

const LIVE_SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

afterEach(() => {
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
});

function readersLiveViews(client: QueryClient): LiveViews {
  liveViewsSignedIn(client, client.getQueryData(whoAmIQuery().queryKey)?.login);
  return liveViewsOf(client);
}

function ReadersLiveView(): ReactNode {
  readersLiveViews(useQueryClient());
  return <AgentConversationPage front sessionId={LIVE_SESSION} />;
}

interface KeptDraftBox {
  readonly keep: (client: QueryClient, draft: string) => void;
  readonly draw: (draft: string) => ReactNode;
  readonly field: () => Promise<HTMLTextAreaElement>;
}

const BOXES = new Map<DraftStoreName, KeptDraftBox>([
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
      field: () => screen.findByLabelText<HTMLTextAreaElement>("Ask a question back"),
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
      draw: () => {
        answerRequests(http.get("/api/v1/agents/:session/messages", () => Response.json([])));
        return <ReadersLiveView />;
      },
      field: async () =>
        within(await screen.findByTestId("agent-composer")).getByRole<HTMLTextAreaElement>(
          "textbox"
        ),
      keep: (client, draft) => {
        const views = readersLiveViews(client);
        views.keepOpen(LIVE_SESSION);
        views.setDraft(LIVE_SESSION, draft);
      },
    },
  ],
]);

for (const [name, box] of BOXES) {
  test(`a kept draft of store \`${name}\` comes back in its box after a reload`, async () => {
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
