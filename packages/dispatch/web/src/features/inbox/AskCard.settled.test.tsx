import { beforeAll, expect, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import type { Ask, AskRead } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCard, type AskCardHead } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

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

for (const [state, ask] of [
  ["answered", answeredAsk()],
  ["withdrawn", withdrawn],
] as const) {
  test(`a framed card's ${state} ask draws Reaches on its reply box's control line`, async () => {
    const { view } = renderCard(
      <AskCard ask={ask} head={HEAD} initialThread={followedThread(ask)} />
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
    <AskCard ask={ask} head={HEAD} initialThread={followedThread(ask)} mode="change" />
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
