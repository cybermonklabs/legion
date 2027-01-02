import { beforeAll, expect, test } from "bun:test";
import type { Ask } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import {
  BODY,
  endAsAReload,
  newQueryClient,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, thread } from "./ask-card-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

const ANSWER = "Ask answer";

const REPLIES = [
  { form: "inline", host: "Ask reply" },
  { form: "collapsed", host: "Ask reply, collapsed" },
] as const;

type ThreadForm = (typeof REPLIES)[number]["form"];

const openAsk = answeredAsk({ answer: null, state: "open" });
const otherOpenAsk = answeredAsk({
  answer: null,
  id: "ask-2",
  question: "Which rollout window?",
  state: "open",
});

const settledAsk = answeredAsk();
const otherSettledAsk = answeredAsk({ id: "ask-2", question: "Which rollout window?" });

interface Page {
  readonly move: (ask: Ask) => void;
  readonly again: (ask: Ask) => void;
  readonly reload: (ask: Ask) => void;
  readonly unmount: () => void;
  readonly user: UserEvent;
}

function drawPage(ask: Ask, form: ThreadForm): Page {
  const user = userEvent.setup();
  let client = signedInAsReader(newQueryClient());
  const tree = (shown: Ask) => (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={client}>
        <AskCard
          ask={shown}
          getAskThread={async () => thread(shown)}
          initialThread={thread(shown)}
          thread={form}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  let view = render(tree(ask));
  return {
    again: (shown) => {
      view.unmount();
      view = render(tree(shown));
    },
    move: (shown) => view.rerender(tree(shown)),
    reload: (shown) => {
      endAsAReload(() => view.unmount());
      client = signedInAsReader(newQueryClient());
      view = render(tree(shown));
    },
    unmount: () => view.unmount(),
    user,
  };
}

function answerField(): HTMLTextAreaElement {
  return screen.getByLabelText<HTMLTextAreaElement>("Ask a question back");
}

function replyField(): HTMLTextAreaElement {
  return screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
}

async function openReply(user: UserEvent, form: ThreadForm): Promise<HTMLTextAreaElement> {
  if (form === "collapsed") {
    await user.click(await screen.findByRole("button", { name: "Write a reply" }));
  }
  return screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
}

async function type(user: UserEvent, field: HTMLTextAreaElement): Promise<void> {
  await user.click(field);
  await user.paste(BODY);
}

test(`${ANSWER} · the card drawn for another ask, then back · typed`, async () => {
  const page = drawPage(openAsk, "inline");
  try {
    await type(page.user, answerField());
    page.move(otherOpenAsk);
    const other = answerField().value;
    page.move(openAsk);
    expect({ back: answerField().value, other }).toEqual({ back: BODY, other: "" });
  } finally {
    page.unmount();
  }
});

test(`${ANSWER} · the card ended, then drawn again · typed`, async () => {
  const page = drawPage(openAsk, "inline");
  try {
    await type(page.user, answerField());
    page.again(openAsk);
    expect(answerField().value).toBe(BODY);
  } finally {
    page.unmount();
  }
});

test(`${ANSWER} · the page reloaded, then back · typed`, async () => {
  const page = drawPage(openAsk, "inline");
  try {
    await type(page.user, answerField());
    page.reload(openAsk);
    expect((await screen.findByLabelText<HTMLTextAreaElement>("Ask a question back")).value).toBe(
      BODY
    );
  } finally {
    page.unmount();
  }
});

for (const { form, host } of REPLIES) {
  test(`${host} · the card drawn for another ask, then back · typed`, async () => {
    const page = drawPage(settledAsk, form);
    try {
      await type(page.user, await openReply(page.user, form));
      page.move(otherSettledAsk);
      const other = replyField().value;
      page.move(settledAsk);
      expect({ back: replyField().value, other }).toEqual({ back: BODY, other: "" });
    } finally {
      page.unmount();
    }
  });

  test(`${host} · the card ended, then drawn again · typed`, async () => {
    const page = drawPage(settledAsk, form);
    try {
      await type(page.user, await openReply(page.user, form));
      page.again(settledAsk);
      expect((await openReply(page.user, form)).value).toBe(BODY);
    } finally {
      page.unmount();
    }
  });

  test(`${host} · the page reloaded, then back · typed`, async () => {
    const page = drawPage(settledAsk, form);
    try {
      await type(page.user, await openReply(page.user, form));
      page.reload(settledAsk);
      expect((await openReply(page.user, form)).value).toBe(BODY);
    } finally {
      page.unmount();
    }
  });
}

test("Ask reply, collapsed · Write a reply closed, then opened · typed", async () => {
  const page = drawPage(settledAsk, "collapsed");
  try {
    await type(page.user, await openReply(page.user, "collapsed"));
    const toggle = screen.getByRole("button", { name: "Write a reply" });
    await page.user.click(toggle);
    const closed = screen.queryByRole("textbox", { name: "Reply" });
    await page.user.click(toggle);
    expect({ closed, text: replyField().value }).toEqual({ closed: null, text: BODY });
  } finally {
    page.unmount();
  }
});
