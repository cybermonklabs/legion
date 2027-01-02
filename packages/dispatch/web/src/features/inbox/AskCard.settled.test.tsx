import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Artifact, Ask, AskRead, Comment } from "@legion/contracts";
import { screen, waitFor, within } from "@testing-library/react";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { quotableSelection } from "../threads/quote-reply";
import { AskCard, type AskCardHead } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import {
  answeredAsk,
  installAskCardApiMocks,
  openAsk,
  renderCard,
  thread,
} from "./ask-card-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

const HEAD: AskCardHead = {
  issue: { status: "in_progress", title: "Release train" },
  priority: { priority: null, priority_from: null, resolved_priority: null },
};

const FOLLOWED = [{ session_id: "0123456789abcdef", since: "2026-09-14T10:00:00Z" }];

function followedThread(ask: Ask): AskRead {
  return { ...thread(ask), followers: FOLLOWED };
}

const withdrawn = answeredAsk({
  answer: null,
  resolution: {
    actor: { id: "session-1", kind: "session" },
    at: "2026-10-08T03:00:00Z",
    kind: "withdrawn",
    reason: "Settled elsewhere.",
  },
  state: "resolved",
});

function reply(id: string, createdAt: string): Comment {
  return {
    anchor: null,
    ask_id: "ask-1",
    author: { id: "session-1", kind: "session" },
    body: `Reply ${id}`,
    created_at: createdAt,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...commentDeliveryFields(),
  };
}

for (const [state, ask] of [
  ["open", answeredAsk({ answer: null, state: "open" })],
  ["answered", answeredAsk()],
  ["withdrawn", withdrawn],
] as const) {
  test(`a framed card's ${state} ask marks each unread reply as the comment and agent threads do`, async () => {
    const read = {
      ...thread(ask),
      replies: [reply("reply-1", "2026-10-08T01:00:00Z"), reply("reply-2", "2026-10-08T02:00:00Z")],
    };
    const { view } = renderCard(
      <AskCard
        ask={ask}
        headFrame={AskCardHeadFrame}
        head={HEAD}
        initialThread={read}
        unread={new Set(["reply-2"])}
      />
    );
    try {
      const replyOf = async (id: string) => {
        const words = await screen.findByText(`Reply ${id}`);
        const drawn = words.closest<HTMLElement>("[data-reply]");
        if (drawn === null) throw new Error(`${id} is drawn outside a reply`);
        return drawn;
      };
      expect(within(await replyOf("reply-2")).getByRole("img", { name: "Unread" })).toBeTruthy();
      expect(within(await replyOf("reply-1")).queryByRole("img", { name: "Unread" })).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

for (const [state, ask] of [
  ["answered", answeredAsk()],
  ["withdrawn", withdrawn],
] as const) {
  test(`a framed card's ${state} decision draws its record in the question's block, and the block's words can be quoted`, async () => {
    const block = document.createElement("section");
    block.setAttribute("data-proof-block-type", "ask");
    const header = document.createElement("div");
    const words = document.createElement("p");
    words.textContent = ask.question;
    const footer = document.createElement("div");
    block.append(header, words, footer);
    const holdBlock = (host: HTMLDivElement | null) => host?.append(block);
    const { view } = renderCard(
      <AskCard
        ask={ask}
        decisionDocument={{
          drawn: <div ref={holdBlock} />,
          slots: { footer, header, question: undefined },
        }}
        headFrame={AskCardHeadFrame}
        head={HEAD}
        initialThread={thread(ask)}
        variant="full"
      />
    );
    try {
      const card = view.container.querySelector<HTMLElement>("[data-ask-card]");
      if (card === null) throw new Error("no card");
      await waitFor(() => expect(footer.querySelector("[data-ask-record]")).not.toBeNull());
      expect(card.querySelectorAll("[data-ask-record]")).toHaveLength(1);
      expect(within(card).getAllByText(ask.question)).toEqual([words]);
      expect(header.querySelector("[data-ask-byline]")).not.toBeNull();
      const selection = getSelection();
      selection?.selectAllChildren(words);
      expect(quotableSelection()?.target.quote).toBeDefined();
    } finally {
      getSelection()?.removeAllRanges();
      view.unmount();
    }
  });
}

test("a framed card's open decision quotes words selected from its block's question into its options", async () => {
  const block = document.createElement("section");
  block.setAttribute("data-proof-block-type", "ask");
  const header = document.createElement("div");
  header.setAttribute("data-quote-skip", "");
  const content = document.createElement("div");
  content.setAttribute("data-proof-block-content", "");
  const words = document.createElement("p");
  words.textContent = "Which release path?";
  content.append(words);
  const footer = document.createElement("div");
  footer.setAttribute("data-quote-skip", "");
  block.append(header, content, footer);
  const holdBlock = (host: HTMLDivElement | null) => host?.append(block);
  const ask = openAsk();
  const { view } = renderCard(
    <AskCard
      ask={ask}
      decisionDocument={{
        drawn: <div ref={holdBlock} />,
        slots: { footer, header, question: undefined },
      }}
      headFrame={AskCardHeadFrame}
      head={HEAD}
      initialThread={thread(ask)}
      variant="full"
    />
  );
  try {
    const [option] = await within(footer).findAllByText("Ship");
    const question = words.firstChild;
    const label = option?.firstChild;
    if (question == null || label == null) throw new Error("no words to select");
    const range = document.createRange();
    range.setStart(question, "Which ".length);
    range.setEnd(label, "Ship".length);
    getSelection()?.removeAllRanges();
    getSelection()?.addRange(range);
    expect(quotableSelection()?.blocks).toEqual(["release path?", "Ship"]);
  } finally {
    getSelection()?.removeAllRanges();
    view.unmount();
  }
});

for (const [state, ask] of [
  ["answered", answeredAsk()],
  ["withdrawn", withdrawn],
] as const) {
  test(`a framed card's ${state} ask draws Reaches on its reply box's control line`, async () => {
    const { view } = renderCard(
      <AskCard
        ask={ask}
        headFrame={AskCardHeadFrame}
        head={HEAD}
        initialThread={followedThread(ask)}
      />
    );
    try {
      const reply = await screen.findByRole("textbox", { name: "Reply" });
      const form = reply.closest("form");
      if (form === null) throw new Error("the reply box stands in no form");
      const reaches = await within(form).findByRole("button", { name: "Reaches 1" });
      const line = reaches.closest<HTMLElement>("[data-ask-box-controls]");
      if (line === null) throw new Error("Reaches stands on no control line");
      expect(within(line).getByRole("button", { name: /^Reply$/ })).toBeTruthy();
    } finally {
      view.unmount();
    }
  });
}

test("a framed card's Change answer draws Reaches on the line of Save answer and Cancel", async () => {
  const ask = answeredAsk();
  const { view } = renderCard(
    <AskCard
      ask={ask}
      headFrame={AskCardHeadFrame}
      head={HEAD}
      initialThread={followedThread(ask)}
      mode="change"
    />
  );
  try {
    const save = await screen.findByRole("button", { name: "Save answer" });
    const line = save.closest<HTMLElement>("[data-ask-box-controls]");
    if (line === null) throw new Error("Save answer stands on no control line");
    expect(await within(line).findByRole("button", { name: "Reaches 1" })).toBeTruthy();
    expect(within(line).getByRole("button", { name: "Cancel" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("an unframed card's answered ask keeps main's reply box, with no Reaches beside it", async () => {
  const ask = answeredAsk();
  const { view } = renderCard(<AskCard ask={ask} initialThread={followedThread(ask)} />);
  try {
    await screen.findByRole("textbox", { name: "Reply" });
    expect(screen.queryByRole("button", { name: /^Reaches/ })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a framed card's withdrawn ask says when it was withdrawn", async () => {
  const { view } = renderCard(
    <AskCard
      ask={withdrawn}
      headFrame={AskCardHeadFrame}
      head={HEAD}
      initialThread={thread(withdrawn)}
    />
  );
  try {
    const record = await screen.findByTestId("ask-ask-1");
    expect(record).toHaveTextContent("Withdrawn");
    expect(record.querySelector('time[datetime="2026-10-08T03:00:00Z"]')).not.toBeNull();
  } finally {
    view.unmount();
  }
});

for (const [state, answer] of [
  ["open", null],
  ["answered", { ...answeredAsk().answer, selected: ["Approve"], text: null }],
] as const) {
  test(`a framed card's ${state} approval of two documents links each at the version it names`, async () => {
    const screenIs = installIntersectionObserver(() => ({}));
    const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
      id: "artifact-2",
      issue_key: "CORE-1",
      primary: false,
      project: "CORE",
      slug: "verification-md",
    } as Artifact);
    const ask = answeredAsk({
      answer: answer as Ask["answer"],
      approval: {
        artifact_id: "artifact-1",
        documents: [
          { artifact_id: "artifact-1", name: "spec.md", requested_version: 12, version: 12 },
          { artifact_id: "artifact-2", name: "verification.md", requested_version: 3, version: 3 },
        ],
        name: "spec.md",
        requested_version: 12,
        version: 12,
      },
      approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
      question: "Approve both?",
      state,
    });
    const { view } = renderCard(
      <AskCard ask={ask} headFrame={AskCardHeadFrame} head={HEAD} initialThread={thread(ask)} />
    );
    try {
      const named = state === "open" ? [", version 12", ", version 3"] : ["\u00a0v12", "\u00a0v3"];
      const links = await waitFor(() => {
        const drawn = [...view.container.querySelectorAll("a")].filter((link) =>
          named.some((version) => link.textContent?.endsWith(version))
        );
        expect(drawn).toHaveLength(2);
        return drawn;
      });
      expect(links.map((link) => [link.textContent, link.getAttribute("href")])).toEqual([
        [`spec.md${named[0]}`, "/issues/CORE-1/artifacts/spec-md?v=12&ask=ask-1"],
        [`verification.md${named[1]}`, "/issues/CORE-1/artifacts/verification-md?v=3&ask=ask-1"],
      ]);
      expect(links[0]?.parentElement).toHaveTextContent(
        `spec.md${named[0]} and verification.md${named[1]}`.replaceAll("\u00a0", " ")
      );
    } finally {
      view.unmount();
      screenIs.restore();
      getArtifactWithVersions.mockRestore();
    }
  });
}

test("a framed card's settled rewritten question draws no wording toggle that changes nothing", async () => {
  const ask = answeredAsk({
    question: "Which train ships first?",
    rewrite: {
      at: "2026-10-08T00:30:00Z",
      by: "person",
      original: { body: "Train?" },
      state: "rewritten",
    },
  });
  const { view } = renderCard(
    <AskCard ask={ask} headFrame={AskCardHeadFrame} head={HEAD} initialThread={thread(ask)} />
  );
  try {
    await screen.findByText("Which train ships first?");
    await screen.findByRole("textbox", { name: "Reply" });
    expect(screen.queryByRole("button", { name: /^(Rewritten|Original)$/ })).toBeNull();
  } finally {
    view.unmount();
  }
});
