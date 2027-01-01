import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the `error` event below is a picture failing to load, which user-event has no form for.
import { fireEvent, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { seedChunk } from "../../__tests__/registry-states";
import { whoAmIQuery } from "../../api/queries";
import { artifactVersionUrl } from "../artifacts/version-address";
import { answeredAsk, firstAnswer, renderCard } from "../inbox/ask-card-fixture";
import { namesValues } from "../refs/agent-registry";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { Body, bodyOf, openAsk } from "./ask-body-fixture";

beforeAll(warmMarkdownRenderer);

afterEach(() => {
  for (const dialog of document.querySelectorAll("dialog")) dialog.remove();
});

const WEB_PICTURE = "https://ci.example.test/flip-rate.png";
const STORED_PICTURE = "/api/v1/issues/CORE-1/artifacts/rollout-png/versions/1";
const FRAME_SIZE = ["h-48", "w-full", "overflow-hidden"];

function draw(node: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  queryClient.setQueryData(["subscribers", "CORE-1"], []);
  seedChunk(queryClient, namesValues({ sessions: ["session-1"] }), []);
  return renderCard(node, queryClient).view;
}

function cardQuestion(container: HTMLElement): HTMLElement {
  const question = bodyOf(container).querySelector<HTMLElement>("[data-ask-question]");
  if (question === null) throw new Error("the card draws no question");
  return question;
}

function askingWith(line: string) {
  return openAsk({ question: `Which release path?\n\nThe map shows both.\n\n${line}` });
}

function lightbox(): HTMLDialogElement | null {
  return document.querySelector<HTMLDialogElement>('dialog[data-testid="picture-lightbox"]');
}

function frameOf(picture: HTMLElement): HTMLElement {
  const frame = picture.closest<HTMLElement>("[data-picture-caption]");
  if (frame === null) throw new Error("the picture is in no frame");
  return frame;
}

test("a web picture in the card's question keeps a fixed frame, and a click opens the whole picture", async () => {
  const user = userEvent.setup();
  const view = draw(<Body framed ask={askingWith(`![Flip rate](${WEB_PICTURE})`)} />);
  try {
    const question = within(cardQuestion(view.container));
    const picture = await question.findByRole("img", { name: "Flip rate" });
    expect(picture).toHaveAttribute("src", WEB_PICTURE);
    expect(frameOf(picture).className.split(" ")).toEqual(expect.arrayContaining(FRAME_SIZE));
    expect(picture.className.split(" ")).toEqual(
      expect.arrayContaining(["size-full", "object-contain"])
    );

    await user.click(picture);
    await waitFor(() => expect(lightbox()?.open).toBe(true));
    expect(lightbox()?.querySelector("img")?.getAttribute("src")).toBe(WEB_PICTURE);
    expect(lightbox()?.querySelector("img")?.className.split(" ")).toEqual(
      expect.arrayContaining(["max-h-full", "max-w-full"])
    );
  } finally {
    view.unmount();
  }
});

test("a keyboard opens the card's question picture at full size", async () => {
  const user = userEvent.setup();
  const view = draw(<Body framed ask={askingWith(`![Flip rate](${WEB_PICTURE})`)} />);
  try {
    const question = within(cardQuestion(view.container));
    const opener = await question.findByRole("button", { name: "Flip rate" });
    opener.focus();
    expect(opener).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(lightbox()?.open).toBe(true));
    expect(lightbox()?.querySelector("img")?.getAttribute("src")).toBe(WEB_PICTURE);
  } finally {
    view.unmount();
  }
});

test("a press a screen reader sends to the picture's button opens it at full size", async () => {
  const view = draw(<Body framed ask={askingWith(`![Flip rate](${WEB_PICTURE})`)} />);
  try {
    const question = within(cardQuestion(view.container));
    (await question.findByRole("button", { name: "Flip rate" })).click();
    expect(lightbox()?.open).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a failed picture keeps the card's frame, with its alt text reachable", async () => {
  const view = draw(<Body framed ask={askingWith(`![Flip rate](${WEB_PICTURE})`)} />);
  try {
    const question = within(cardQuestion(view.container));
    const picture = await question.findByRole("img", { name: "Flip rate" });
    const frame = frameOf(picture);
    const box = frame.className;
    // A picture failing to load is an `error` event, which user-event has no form for.
    fireEvent.error(picture);
    await waitFor(() => expect(frame.querySelector("img")).toBeNull());
    expect(frame.className).toBe(box);
    expect(question.getByRole("img", { name: "Flip rate" })).toHaveTextContent("Flip rate");
  } finally {
    view.unmount();
  }
});

test("a stored picture in the card's question keeps the same frame and opens at full size", async () => {
  const user = userEvent.setup();
  const view = draw(
    <Body framed ask={askingWith("![Rollout map](dispatch://CORE-1/artifact/rollout-png@v1)")} />
  );
  try {
    const question = within(cardQuestion(view.container));
    const picture = await question.findByRole("img", { name: "Rollout map" });
    expect(picture).toHaveAttribute("src", STORED_PICTURE);
    expect(frameOf(picture).className.split(" ")).toEqual(expect.arrayContaining(FRAME_SIZE));
    expect(picture.className.split(" ")).toEqual(
      expect.arrayContaining(["size-full", "object-contain"])
    );

    await user.click(picture);
    await waitFor(() => expect(lightbox()?.open).toBe(true));
    expect(lightbox()?.querySelector("img")?.getAttribute("src")).toBe(STORED_PICTURE);
  } finally {
    view.unmount();
  }
});

const STORED_ID = "3f0c6f3e-6f0a-4f43-9d7c-0d5c6f1c2b7a";
const BY_ID = `/api/v2/artifacts/${STORED_ID}/versions/2`;
const OLD_ADDRESSES = `![By slug](${STORED_PICTURE}) ![By id](${BY_ID})\n\n[the page](${STORED_PICTURE}) and [the bytes](${BY_ID})`;

for (const [kind, ask] of [
  ["a question", askingWith(OLD_ADDRESSES)],
  ["an answer", answeredAsk({ answer: { ...firstAnswer, selected: [], text: OLD_ADDRESSES } })],
] as const) {
  test(`${kind} draws a picture and a link at an old file address by one that lives on`, async () => {
    const view = draw(<Body framed ask={ask} />);
    try {
      const text = within(view.container);
      const bySlug = await text.findByRole("img", { name: "By slug" });
      expect(bySlug.closest("[data-dispatch-picture]")).toHaveAttribute(
        "data-dispatch-picture",
        "dispatch://CORE-1/artifact/rollout-png@v1"
      );
      const living = artifactVersionUrl(STORED_ID, 2);
      expect(await text.findByRole("img", { name: "By id" })).toHaveAttribute("src", living);
      expect(text.getByRole("link", { name: "the page" })).toHaveAttribute(
        "href",
        "/issues/CORE-1/artifacts/rollout-png?v=1"
      );
      expect(text.getByRole("link", { name: "the bytes" })).toHaveAttribute("href", living);
    } finally {
      view.unmount();
    }
  });
}

for (const [kind, words, src] of [
  ["web", `![Flip rate](${WEB_PICTURE})`, WEB_PICTURE],
  ["stored", "![Flip rate](dispatch://CORE-1/artifact/rollout-png@v1)", STORED_PICTURE],
] as const) {
  test(`a ${kind} picture inside a link keeps the card's frame, and a click follows the link`, async () => {
    const user = userEvent.setup();
    const view = draw(<Body framed ask={askingWith(`[${words}](https://ci.example.test/run)`)} />);
    const followed: string[] = [];
    const record = (event: MouseEvent) => {
      const link = event.target instanceof Element ? event.target.closest("a") : null;
      if (link !== null && !event.defaultPrevented) followed.push(link.href);
      event.preventDefault();
    };
    document.addEventListener("click", record);
    try {
      const question = within(cardQuestion(view.container));
      const picture = await question.findByRole("img", { name: "Flip rate" });
      expect(picture).toHaveAttribute("src", src);
      expect(frameOf(picture).className.split(" ")).toEqual(expect.arrayContaining(FRAME_SIZE));
      expect(question.getByRole("link", { name: "Flip rate" })).toContainElement(picture);
      expect(question.queryByRole("button", { name: "Flip rate" })).toBeNull();
      expect(picture).not.toHaveClass("cursor-zoom-in");

      await user.click(picture);
      expect(followed).toEqual(["https://ci.example.test/run"]);
      expect(lightbox()).toBeNull();
    } finally {
      document.removeEventListener("click", record);
      view.unmount();
    }
  });
}

const CLOSED = [
  ["answered", answeredAsk({ question: `Which release path?\n\n![Flip rate](${WEB_PICTURE})` })],
  [
    "withdrawn",
    openAsk({
      question: `Which release path?\n\n![Flip rate](${WEB_PICTURE})`,
      resolution: {
        actor: { id: "alice", kind: "user" },
        at: "2026-10-08T03:00:00Z",
        kind: "declined",
        reason: "Not mine to answer.",
      },
      state: "resolved",
    }),
  ],
] as const;

for (const [closing, ask] of CLOSED) {
  test(`the Inbox card's ${closing} question keeps the open question's frame`, async () => {
    const view = draw(<Body ask={ask} framed />);
    try {
      const record = within(bodyOf(view.container));
      const picture = await record.findByRole("img", { name: "Flip rate" });
      expect(frameOf(picture).className.split(" ")).toEqual(expect.arrayContaining(FRAME_SIZE));
    } finally {
      view.unmount();
    }
  });
}

test("a card outside the Inbox draws its question's picture at its own size", async () => {
  const view = draw(<Body ask={askingWith(`![Flip rate](${WEB_PICTURE})`)} />);
  try {
    const question = within(cardQuestion(view.container));
    const picture = await question.findByRole("img", { name: "Flip rate" });
    expect(picture.closest("[data-picture-caption]")).toBeNull();
    expect(picture.className.split(" ")).not.toContain("size-full");
  } finally {
    view.unmount();
  }
});
