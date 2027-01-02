import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import type { Ask, AskWithTrees } from "../../api/types";
import { askSettledState } from "../inbox/AskFrameHead";
import { answeredAsk } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { AnswerTakeBackControl } from "./AskAnswerResult";
import { AskCompletionCard } from "./AskCompletionCard";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

const AT = "2026-10-08T01:00:00Z";

const SPEC = { artifact_id: "artifact-1", name: "spec.md", requested_version: 2, version: 2 };
const CHECKS = {
  artifact_id: "artifact-v",
  name: "verification.md",
  requested_version: 1,
  version: 1,
};

function approvalAsk(selected: string, documents: (typeof SPEC)[], text: string | null = null) {
  return answeredAsk({
    answer: { at: AT, selected: [selected], text, user: "alice" },
    approval: {
      artifact_id: "artifact-1",
      documents,
      name: "spec.md",
      requested_version: 2,
      version: 2,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    kind: "approval",
    options: [
      { description: "Approve this version of the document.", label: "Approve" },
      { description: "Say what must change before it can be approved.", label: "Request changes" },
    ],
    question: "Approve spec.md (version 2) and verification.md (version 1)? The live sync.",
  } as Partial<Ask>);
}

function optionsAsk(text: string | null): Ask {
  return answeredAsk({
    answer: { at: AT, selected: ["Mirror first"], text, user: "alice" },
    options: [
      { description: "Move the ledger first.", label: "Ledger first" },
      { description: "The ledger follows a day later.", label: "Mirror first" },
      { description: "Both in one window.", label: "Both at once" },
    ],
    question: "Which service moves first?",
  });
}

function draw(
  ask: Ask,
  viewer = "alice",
  onChangeAnswer?: () => void,
  takeBack?: AnswerTakeBackControl
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: viewer });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <AskCompletionCard
          artifactSlug={undefined}
          ask={ask as AskWithTrees}
          edits={[]}
          framed
          onChangeAnswer={onChangeAnswer}
          takeBack={takeBack}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

function result(): HTMLElement {
  const found = document.querySelector<HTMLElement>("[data-ask-result]");
  if (found === null) throw new Error("the card draws no result");
  return found;
}

const INLINE = new Set(["A", "B", "CODE", "EM", "I", "SPAN", "STRONG", "TIME"]);

function words(root: Element): string {
  const parts: string[] = [];
  const walk = (node: Node, top: boolean) => {
    if (node.nodeType === Node.TEXT_NODE) {
      parts.push(node.textContent ?? "");
      return;
    }
    if (!(node instanceof Element) || (!top && node.hasAttribute("hidden"))) return;
    const block = !INLINE.has(node.tagName) || node.classList.contains("block");
    if (block) parts.push(" ");
    for (const child of node.childNodes) walk(child, false);
    if (block) parts.push(" ");
  };
  walk(root, true);
  return parts.join("").replace(/\s+/g, " ").trim();
}

test("an approval of two documents says once who approved which versions, with no choices left", async () => {
  const view = draw(approvalAsk("Approve", [SPEC, CHECKS]));
  try {
    await waitFor(() =>
      expect(words(result())).toMatch(/^You approved spec\.md v2 and verification\.md v1 · /)
    );
    const card = view.container;
    expect(card.textContent).not.toContain("Approve this version of the document.");
    expect(card.textContent).not.toContain("Say what must change");
    expect(card.textContent).not.toContain("Answered by");
    expect(card.textContent?.match(/verification\.md/g)).toHaveLength(2);
    const link = within(result()).getByRole("link", { name: /^spec\.md\sv2$/ });
    expect(link.className).toContain("text-prose-link");
    expect(link.textContent).toBe("spec.md\u00a0v2");
    expect(link.getAttribute("href")).toMatch(/[?&]v=2(&|$)/);
    expect(card.querySelector("[data-ask-change-answer]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an approval of one document by another person names that person", async () => {
  const view = draw(approvalAsk("Approve", [SPEC]), "bob");
  try {
    await waitFor(() => expect(words(result())).toMatch(/^alice approved spec\.md v2 · /));
  } finally {
    view.unmount();
  }
});

test("a request for changes says so over both documents and keeps the note under it", async () => {
  const view = draw(
    approvalAsk("Request changes", [SPEC, CHECKS], "Name the rollback path.\n\nSay who signs off.")
  );
  try {
    await waitFor(() =>
      expect(words(result())).toMatch(
        /^You requested changes to spec\.md v2 and verification\.md v1 · .*Name the rollback path\. Say who signs off\.$/
      )
    );
    expect(result().dataset.askResult).toBe("changes_requested");
  } finally {
    view.unmount();
  }
});

test("a question with options leads with the chosen one, then the note, then who answered, and folds the rest", async () => {
  const user = userEvent.setup();
  const view = draw(optionsAsk("Mirror first, for one more day."));
  try {
    await waitFor(() =>
      expect(words(result())).toMatch(
        /^Mirror first The ledger follows a day later\. Mirror first, for one more day\. You answered · .* 2 other options$/
      )
    );
    const fold = screen.getByRole("button", { name: "2 other options" });
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    const folded = document.getElementById(fold.getAttribute("aria-controls") ?? "");
    expect(folded?.hidden).toBe(true);
    await user.click(fold);
    expect(fold.getAttribute("aria-expanded")).toBe("true");
    expect(folded?.hidden).toBe(false);
    expect(words(folded as HTMLElement)).toBe(
      "Ledger first Move the ledger first. Both at once Both in one window."
    );
  } finally {
    view.unmount();
  }
});

test("Change answer sits in the quiet line after the time, once", async () => {
  const user = userEvent.setup();
  let pressed = 0;
  const view = draw(optionsAsk(null), "alice", () => {
    pressed += 1;
  });
  try {
    const change = await screen.findByRole("button", { name: "Change answer" });
    expect(view.container.querySelectorAll("[data-ask-change-answer]")).toHaveLength(1);
    expect(change.hasAttribute("data-ask-change-answer")).toBe(true);
    const line = change.closest("p");
    expect(line?.className.split(" ")).toContain("text-xs");
    const ink = result().className.split(" ").at(-1) as string;
    expect(line?.className.split(" ")).not.toContain(ink);
    expect(change.closest(".inline-flex")?.className.split(" ")).toContain(ink);
    expect(words(line as HTMLElement)).toMatch(/^You answered · .+ · Change answer$/);
    await user.click(change);
    expect(pressed).toBe(1);
  } finally {
    view.unmount();
  }
});

test("Take back answer follows Change answer in the quiet line, and waits while it is pending", async () => {
  const user = userEvent.setup();
  let taken = 0;
  const view = draw(optionsAsk(null), "alice", () => {}, {
    held: false,
    label: "Take back answer",
    pending: false,
    press: () => {
      taken += 1;
    },
  });
  try {
    const takeBack = await screen.findByRole("button", { name: "Take back answer" });
    expect(view.container.querySelectorAll("[data-ask-take-back]")).toHaveLength(1);
    expect(takeBack.hasAttribute("data-ask-take-back")).toBe(true);
    expect(words(takeBack.closest("p") as HTMLElement)).toMatch(
      /^You answered · .+ · Change answer · Take back answer$/
    );
    await user.click(takeBack);
    expect(taken).toBe(1);
  } finally {
    view.unmount();
  }
  const pending = draw(optionsAsk(null), "alice", () => {}, {
    held: false,
    label: "Take back answer",
    pending: true,
    press: () => {},
  });
  try {
    expect(await screen.findByRole("button", { name: "Taking back…" })).toBeTruthy();
  } finally {
    pending.unmount();
  }
});

test("a held Take back answer reads busy under its own label and takes no press", async () => {
  const user = userEvent.setup();
  let taken = 0;
  const view = draw(optionsAsk(null), "alice", () => {}, {
    held: true,
    label: "Take back answer",
    pending: false,
    press: () => {
      taken += 1;
    },
  });
  try {
    const held = await screen.findByRole("button", { name: "Take back answer" });
    expect(held).toHaveAttribute("aria-busy", "true");
    expect(held).toHaveAttribute("aria-disabled", "true");
    await user.click(held);
    expect(taken, "a press on the held Take back answer takes nothing back").toBe(0);
  } finally {
    view.unmount();
  }
});

test("the framed card draws no Take back answer when it is not offered", async () => {
  const view = draw(optionsAsk(null), "alice", () => {});
  try {
    await screen.findByRole("button", { name: "Change answer" });
    expect(view.container.querySelector("[data-ask-take-back]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("one option left over folds under 1 other option", async () => {
  const view = draw(
    answeredAsk({ answer: { at: AT, selected: ["Ship"], text: null, user: "alice" } })
  );
  try {
    expect(await screen.findByRole("button", { name: "1 other option" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a free answer is its words, then who answered", async () => {
  const view = draw(
    answeredAsk({
      answer: { at: AT, selected: [], text: "Move the mirror on Sunday.", user: "alice" },
      options: [],
    }),
    "bob"
  );
  try {
    await waitFor(() =>
      expect(words(result())).toMatch(/^Move the mirror on Sunday\. alice answered · /)
    );
  } finally {
    view.unmount();
  }
});

test("the settled question keeps the open card's type, so nothing above the result moves", () => {
  const view = draw(optionsAsk(null));
  try {
    const question = screen
      .getByText("Which service moves first?")
      .closest("[data-ask-header] > div");
    expect(question?.className.split(" ")).toEqual(
      expect.arrayContaining(["text-sm", "leading-5", "touch-floor:leading-6"])
    );
    expect(question?.className).not.toContain("font-medium");
  } finally {
    view.unmount();
  }
});

for (const frame of ["card", "block", "inset"] as const) {
  test(`the unframed ${frame} card keeps its own record: every option, Answered by, no result line`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <AskCompletionCard
            artifactSlug={undefined}
            ask={optionsAsk("Mirror first, for one more day.") as AskWithTrees}
            edits={[]}
            frame={frame}
          />
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
      await waitFor(() => expect(view.container.textContent).toContain("Answered by"));
      expect(view.container.querySelector("[data-ask-result]")).toBeNull();
      for (const label of ["Ledger first", "Mirror first", "Both at once"]) {
        expect(view.container.textContent).toContain(label);
      }
      expect(screen.queryByRole("button", { name: /other option/ })).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

test("the bar names the version of a one-document approval and none for two", () => {
  expect(askSettledState(approvalAsk("Approve", [SPEC]))).toEqual({ version: 2, word: "Approved" });
  expect(askSettledState(approvalAsk("Approve", [SPEC, CHECKS]))).toEqual({
    version: undefined,
    word: "Approved",
  });
});
