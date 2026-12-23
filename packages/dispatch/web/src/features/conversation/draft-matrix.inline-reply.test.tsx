import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import {
  alice,
  BODY,
  commentA,
  endAsAReload,
  expectedBack,
  HELD,
  type Held,
  heldIn,
  keptInSight,
  listTurn,
  NOTHING_READ,
  newQueryClient,
  noteIn,
  REFUSAL,
  REFUSED_NOTE,
  replyField,
  signedInAsReader,
  stubLists,
  tab,
} from "../../__tests__/draft-matrix-fixture";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { api } from "../../api/client";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { threadReplySendKey } from "./usePhoneThread";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeAll(warmMarkdownRenderer);

const HOST = "inline reply";

interface Page {
  readonly createComment: Mock<typeof api.createComment>;
  readonly reload: () => Promise<void>;
  readonly restore: () => void;
  readonly user: UserEvent;
}

async function listed(): Promise<void> {
  await waitFor(() =>
    expect(document.querySelector('[data-turn="comment:comment-a"]')).not.toBe(null)
  );
}

async function openConversation(stopped: boolean, phone = false, signedIn = false): Promise<Page> {
  const user = userEvent.setup();
  const queryClient = signedIn ? signedInAsReader(newQueryClient()) : newQueryClient();
  const reads = stubLists({ comments: [commentA] });
  const createComment = spyOn(api, "createComment");
  if (stopped) {
    await stopSend(
      queryClient,
      threadReplySendKey(["conversation-composer", "CORE-1"], commentA.id),
      sentRequest(BODY, { actor: alice, excerpt: "", id: commentA.id, parentKind: "comment" }),
      [createComment]
    );
  }
  createComment.mockRejectedValue(REFUSAL);
  const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
  let view = render(tab(NOTHING_READ, true, queryClient));
  await listed();
  return {
    createComment,
    reload: async () => {
      endAsAReload(() => view.unmount());
      view = render(tab(NOTHING_READ, true, signedInAsReader(newQueryClient())));
      await listed();
    },
    restore: () => {
      view.unmount();
      restoreViewport();
      createComment.mockRestore();
      reads.restore();
    },
    user,
  };
}

const turn = () => listTurn(commentA.id);

async function expand(user: UserEvent, phone: boolean): Promise<HTMLElement> {
  await user.click(within(turn()).getByRole("button", { name: "Expand thread" }));
  return phone ? screen.findByRole("dialog", { name: "Thread" }) : turn();
}

async function holdInCard(page: Page, held: Held, phone = false): Promise<HTMLElement> {
  const place = await expand(page.user, phone);
  if (held === "stopped") {
    expect(noteIn(place)).toBe("stopped");
    return place;
  }
  const field = replyField(place);
  await page.user.click(field);
  await page.user.paste(BODY);
  if (held === "refused") {
    const form = field.closest("form");
    if (form === null) throw new Error("expected the card's reply form");
    await page.user.click(within(form).getByRole("button", { name: "Send" }));
    await within(place).findByText(REFUSED_NOTE);
  }
  return place;
}

for (const held of HELD) {
  test(`${HOST} · Back, then back (phone thread view) · ${held}`, async () => {
    const page = await openConversation(held === "stopped", true);
    try {
      const dialog = await holdInCard(page, held, true);
      await page.user.click(within(dialog).getByRole("button", { name: "Back" }));
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBe(null));
      expect(heldIn(await expand(page.user, true))).toEqual(expectedBack(held));
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Reply on its comment, then back · ${held}`, async () => {
    const page = await openConversation(held === "stopped");
    try {
      await holdInCard(page, held);
      await page.user.click(within(turn()).getByRole("button", { name: "Reply" }));
      const docked = screen.getByRole("textbox", { name: "Comment" }).closest("form");
      if (docked === null) throw new Error("expected the docked composer");
      const away = {
        cardReply: within(turn()).queryAllByRole("textbox", { name: "Reply" }).length,
        dockedQuotes: within(docked).queryByText(/Comment A/) !== null,
      };
      await page.user.click(within(docked).getByRole("button", { name: "Cancel reply" }));
      expect({ away, back: heldIn(turn()) }).toEqual({
        away: { cardReply: 0, dockedQuotes: true },
        back: expectedBack(held),
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · phone · Reply on its comment, then back (phone thread view) · ${held}`, async () => {
    const page = await openConversation(held === "stopped", true);
    try {
      const dialog = await holdInCard(page, held, true);
      await page.user.click(within(dialog).getByRole("button", { name: "Reply" }));
      const away = {
        cardReply: within(dialog).queryAllByRole("textbox", { name: "Reply" }).length,
        threadComposer: within(dialog).queryAllByRole("form", { name: "Comment composer" }).length,
      };
      await page.user.click(within(dialog).getByRole("button", { name: "Cancel reply" }));
      expect({ away, back: heldIn(dialog) }).toEqual({
        away: { cardReply: 0, threadComposer: 1 },
        back: expectedBack(held),
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · thread collapsed by the host, then opened · ${held}`, async () => {
    const page = await openConversation(held === "stopped");
    try {
      await holdInCard(page, held);
      await page.user.click(within(turn()).getByRole("button", { name: "Collapse thread" }));
      expect(heldIn(await expand(page.user, false))).toEqual(expectedBack(held));
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Cancel reply · ${held}`, async () => {
    const page = await openConversation(held === "stopped");
    try {
      const place = await holdInCard(page, held);
      await page.user.click(within(place).getByRole("button", { name: "Cancel reply" }));
      const kept = keptInSight(BODY);
      const back = heldIn(await expand(page.user, false));
      expect({ back, kept }).toEqual({ back: expectedBack(held), kept: true });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Escape in the field · ${held}`, async () => {
    const page = await openConversation(held === "stopped");
    try {
      const place = await holdInCard(page, held);
      await page.user.click(replyField(place));
      await page.user.keyboard("{Escape}");
      const kept = keptInSight(BODY);
      const back = heldIn(await expand(page.user, false));
      expect({ back, kept }).toEqual({ back: expectedBack(held), kept: true });
    } finally {
      page.restore();
    }
  });
}

test(`${HOST} · Close, then Discard draft? · cannot make: the card's reply draws no Close`, async () => {
  const page = await openConversation(false);
  try {
    const place = await holdInCard(page, "typed");
    const form = replyField(place).closest("form");
    if (form === null) throw new Error("expected the card's reply form");
    expect(within(form).queryAllByRole("button", { name: "Close" }).length).toBe(0);
  } finally {
    page.restore();
  }
});

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · ${held}`, async () => {
    const page = await openConversation(held === "stopped", false, true);
    try {
      await holdInCard(page, held);
      await page.reload();
      expect(heldIn(await expand(page.user, false))).toEqual(expectedBack(held));
    } finally {
      page.restore();
    }
  });
}
