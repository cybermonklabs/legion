import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import type { Ask, AskWithTrees } from "../../api/types";
import { askAnswerBand, textPrimaryOnSurface } from "../../theme/classes";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import { askSettledState } from "../inbox/AskFrameHead";
import { answeredAsk } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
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

function draw(ask: Ask, viewer = "alice", onChangeAnswer?: () => void) {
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

function part(name: string): HTMLElement {
  const found = result().querySelector<HTMLElement>(`[data-ask-result-${name}]`);
  if (found === null) throw new Error(`the result draws no ${name}`);
  return found;
}

function band(): HTMLElement {
  return part("headline").closest(".rounded-lg") as HTMLElement;
}

function choices(): { chosen: boolean; description: string | null; label: string }[] {
  const list = within(result()).getByRole("list", { name: "Options" });
  return within(list)
    .getAllByRole("listitem")
    .map((row) => ({
      chosen: within(row).queryByRole("img", { name: "Selected" }) !== null,
      description: row.querySelector("[data-ask-option-description]")?.textContent?.trim() ?? null,
      label: row.querySelector("[data-ask-option-label]")?.textContent?.trim() ?? "",
    }));
}

const APPROVAL_CHOICES = [
  { description: "Approve this version of the document.", label: "Approve" },
  { description: "Say what must change before it can be approved.", label: "Request changes" },
];

test("an approval of two documents leads with who approved which versions, then both choices with their instructions", async () => {
  const view = draw(approvalAsk("Approve", [SPEC, CHECKS]));
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You approved"));
    expect(words(band())).toMatch(/^You approved spec\.md v2 and verification\.md v1 \S.*$/);
    expect(band().className).toContain(askAnswerBand.main.approved.band);
    expect(choices()).toEqual([
      { ...APPROVAL_CHOICES[0], chosen: true },
      { ...APPROVAL_CHOICES[1], chosen: false },
    ]);
    const card = view.container;
    expect(card.textContent).not.toContain("Answered by");
    const link = within(band()).getByRole("link", { name: /^spec\.md\sv2$/ });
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
    await waitFor(() => expect(words(part("headline"))).toBe("alice approved"));
    expect(words(band())).toMatch(/^alice approved spec\.md v2 \S/);
  } finally {
    view.unmount();
  }
});

test("an approval whose document cannot be read keeps no empty row for its links", async () => {
  const { approval_artifact: _unread, ...ask } = approvalAsk("Approve", [SPEC], "Ship it.");
  const view = draw(ask, "bob");
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("alice approved"));
    const grid = part("headline").parentElement as HTMLElement;
    expect([...grid.children]).toEqual([part("headline"), part("note"), part("when")]);
    expect(part("note").className.split(" ")).toContain("row-start-2");
    expect(within(band()).queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a request for changes says so over both documents, keeps the note in the band and both choices under it", async () => {
  const view = draw(
    approvalAsk("Request changes", [SPEC, CHECKS], "Name the rollback path.\n\nSay who signs off.")
  );
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You requested changes"));
    expect(result().dataset.askResult).toBe("changes_requested");
    expect(band().className.split(" ")).toEqual(
      expect.arrayContaining(["border-callout-warning-line", "bg-surface-muted"])
    );
    expect(band().className).not.toContain("bg-callout-warning");
    expect(words(part("note"))).toBe("Name the rollback path. Say who signs off.");
    expect(band().contains(part("note"))).toBe(true);
    expect(words(band())).toMatch(
      /^You requested changes spec\.md v2 and verification\.md v1 Name the rollback path\. Say who signs off\. \S.*$/
    );
    expect(choices()).toEqual([
      { ...APPROVAL_CHOICES[0], chosen: false },
      { ...APPROVAL_CHOICES[1], chosen: true },
    ]);
  } finally {
    view.unmount();
  }
});

test("one choice names the chosen label in the band, then every choice stands with its instruction", async () => {
  const view = draw(optionsAsk("Mirror first, for one more day."));
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You chose Mirror first"));
    expect(result().dataset.askResult).toBe("answered");
    expect(band().className).toContain(askAnswerBand.main.neutral.band);
    expect(words(part("note"))).toBe("Mirror first, for one more day.");
    expect(choices()).toEqual([
      { chosen: false, description: "Move the ledger first.", label: "Ledger first" },
      { chosen: true, description: "The ledger follows a day later.", label: "Mirror first" },
      { chosen: false, description: "Both in one window.", label: "Both at once" },
    ]);
    expect(screen.queryByRole("button", { name: /other option/ })).toBeNull();
    expect(view.container.querySelector("[hidden]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("only the chosen label has the full ink; the others take the muted ink of their instructions", async () => {
  const view = draw(optionsAsk(null));
  try {
    const rows = await within(await screen.findByRole("list", { name: "Options" })).findAllByRole(
      "listitem"
    );
    const inks = rows.map((row) => ({
      description: row.querySelector("[data-ask-option-description]")?.className.split(" ") ?? [],
      label: row.querySelector("[data-ask-option-label]")?.className.split(" ") ?? [],
    }));
    expect(inks.map(({ label }) => label.includes(textPrimaryOnSurface))).toEqual([
      false,
      true,
      false,
    ]);
    expect(inks.map(({ label }) => label.includes(textMutedOnSurface))).toEqual([
      true,
      false,
      true,
    ]);
    for (const { description, label } of inks) {
      expect(description).toContain(textMutedOnSurface);
      expect(label).toContain("font-medium");
    }
  } finally {
    view.unmount();
  }
});

test("a label and its instruction are separate cells of one shared grid", async () => {
  const view = draw(optionsAsk(null));
  try {
    const list = await within(await screen.findByRole("list", { name: "Options" })).findAllByRole(
      "listitem"
    );
    for (const row of list) {
      expect(row.className.split(" ")).toEqual(
        expect.arrayContaining(["col-span-full", "grid-cols-subgrid"])
      );
      const label = row.querySelector("[data-ask-option-label]");
      const description = row.querySelector("[data-ask-option-description]");
      expect(label?.parentElement).toBe(row);
      expect(description?.parentElement).toBe(row);
      expect(label?.contains(description ?? null)).toBe(false);
    }
    const grid = list[0]?.parentElement as HTMLElement;
    expect(grid.className).toContain("grid-cols-[1rem_minmax(0,1fr)]");
    expect(grid.className).toContain(
      "@min-[30rem]/ask-options:grid-cols-[1rem_fit-content(40%)_minmax(0,1fr)]"
    );
    expect(grid.parentElement?.className).toContain("@container/ask-options");
  } finally {
    view.unmount();
  }
});

test("a choice with no instruction is its label alone, across both columns", async () => {
  const view = draw(
    answeredAsk({ answer: { at: AT, selected: ["Ship"], text: null, user: "alice" } })
  );
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You chose Ship"));
    expect(choices()).toEqual([
      { chosen: true, description: null, label: "Ship" },
      { chosen: false, description: null, label: "Hold" },
    ]);
    const label = result().querySelector("[data-ask-option-label]");
    expect(label?.className.split(" ")).toContain("-col-end-1");
  } finally {
    view.unmount();
  }
});

test("a chosen label with a link reads as words in the headline; only the list keeps the link", async () => {
  const label = "[Read rollout plan](https://example.com/rollout-plan) with `flags` and *care*";
  const view = draw(
    answeredAsk({
      answer: { at: AT, selected: [label], text: null, user: "alice" },
      options: [
        { description: "Follow the plan.", label },
        { description: "Wait a day.", label: "Hold" },
      ],
      question: "Which path?",
    }),
    "alice",
    () => undefined
  );
  try {
    await waitFor(() =>
      expect(words(part("headline"))).toBe("You chose Read rollout plan with flags and care")
    );
    expect(within(part("headline")).queryByRole("link")).toBeNull();
    const list = within(result()).getByRole("list", { name: "Options" });
    await waitFor(() =>
      expect(within(list).getAllByRole("link", { name: "Read rollout plan" })).toHaveLength(1)
    );
    expect(within(view.container).getAllByRole("link", { name: "Read rollout plan" })).toHaveLength(
      1
    );
  } finally {
    view.unmount();
  }
});

test("a chosen label that is only a picture leaves no words to name, so the headline says who answered", async () => {
  const label = "![Deploy the canary](https://example.com/canary.png)";
  const view = draw(
    answeredAsk({
      answer: { at: AT, selected: [label], text: null, user: "alice" },
      options: [{ label }, { label: "Wait" }],
      question: "Which path?",
    }),
    "alice"
  );
  try {
    const list = within(result()).getByRole("list", { name: "Options" });
    await waitFor(() =>
      expect(within(list).getByRole("img", { name: "Deploy the canary" })).toBeTruthy()
    );
    expect(words(part("headline"))).toBe("You answered");
  } finally {
    view.unmount();
  }
});

test("several choices count what was chosen of all, and tick each one", async () => {
  const view = draw(
    answeredAsk({
      answer: { at: AT, selected: ["Ledger first", "Both at once"], text: null, user: "alice" },
      multiple: true,
      options: [
        { description: "Move the ledger first.", label: "Ledger first" },
        { description: "The ledger follows a day later.", label: "Mirror first" },
        { description: "Both in one window.", label: "Both at once" },
        { description: "Wait for the next window.", label: "Neither yet" },
      ],
    })
  );
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You chose 2 of 4"));
    expect(choices().map(({ chosen }) => chosen)).toEqual([true, false, true, false]);
  } finally {
    view.unmount();
  }
});

test("a free answer says who answered and keeps the words in the band", async () => {
  const view = draw(
    answeredAsk({
      answer: { at: AT, selected: [], text: "Move the mirror on Sunday.", user: "alice" },
      options: [],
    }),
    "bob"
  );
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("alice answered"));
    expect(words(part("note"))).toBe("Move the mirror on Sunday.");
    expect(within(result()).queryByRole("list", { name: "Options" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("Change answer comes last in the band, after the note and the time, underlined in the quiet ink", async () => {
  const user = userEvent.setup();
  let pressed = 0;
  const view = draw(optionsAsk("Mirror first, for one more day."), "alice", () => {
    pressed += 1;
  });
  try {
    const change = await screen.findByRole("button", { name: "Change answer" });
    expect(view.container.querySelectorAll("[data-ask-change-answer]")).toHaveLength(1);
    const line = part("when");
    expect(line.contains(change)).toBe(true);
    expect(line.className.split(" ")).toEqual(
      expect.arrayContaining(["text-xs", askAnswerBand.main.quiet])
    );
    expect(words(line)).toMatch(/^\S.* · Change answer$/);
    const grid = part("headline").parentElement as HTMLElement;
    expect([...grid.children]).toEqual([part("headline"), part("note"), line]);
    const narrow = line.className.split(" ");
    expect(narrow).toEqual(expect.arrayContaining(["col-start-1", "row-start-3"]));
    expect(narrow).not.toContain("whitespace-nowrap");
    expect(narrow).toEqual(
      expect.arrayContaining([
        "@min-[30rem]/ask-result:row-start-1",
        "@min-[30rem]/ask-result:col-start-2",
      ])
    );
    expect(grid.className.split(" ")).toEqual(
      expect.arrayContaining(["grid-cols-[minmax(0,1fr)]", "any-pointer-coarse:gap-y-4"])
    );
    expect(band().className.split(" ")).toContain("items-baseline");
    expect(change.parentElement?.closest("span")?.className.split(" ")).toContain(
      "[&_button]:underline"
    );
    await user.click(change);
    expect(pressed).toBe(1);
  } finally {
    view.unmount();
  }
});

test("without Change answer the time stands at the right end of the headline's line while both fit", async () => {
  const view = draw(approvalAsk("Request changes", [SPEC, CHECKS], "Name the rollback path."));
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You requested changes"));
    const line = part("when");
    expect(line.className.split(" ")).toEqual(
      expect.arrayContaining([
        "col-start-1",
        "row-start-4",
        "whitespace-nowrap",
        "@min-[16rem]/ask-result:col-start-2",
        "@min-[16rem]/ask-result:row-start-1",
        "@min-[30rem]/ask-result:col-start-3",
      ])
    );
    const grid = part("headline").parentElement as HTMLElement;
    expect(grid.className.split(" ")).toEqual(
      expect.arrayContaining([
        "grid-cols-[minmax(0,1fr)]",
        "@min-[16rem]/ask-result:grid-cols-[minmax(0,1fr)_auto]",
        "@min-[30rem]/ask-result:grid-cols-[fit-content(60%)_minmax(0,1fr)_auto]",
      ])
    );
    expect(grid.lastElementChild).toBe(line);
    expect(part("note").className.split(" ")).toContain("row-start-3");
  } finally {
    view.unmount();
  }
});

test("the settled question keeps the open card's type and place, in the secondary ink", () => {
  const view = draw(optionsAsk(null));
  try {
    const question = screen
      .getByText("Which service moves first?")
      .closest("[data-ask-header] > div");
    const classes = question?.className.split(" ");
    expect(classes).toEqual(
      expect.arrayContaining([
        "text-sm",
        "leading-5",
        "touch-floor:leading-6",
        textSecondaryOnSurface,
      ])
    );
    expect(classes).not.toContain(textPrimaryOnSurface);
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
