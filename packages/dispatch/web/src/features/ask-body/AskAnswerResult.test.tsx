import { afterEach, beforeAll, expect, test } from "bun:test";
import type { Ask, AskWithTrees } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { askAnswerBand, textPrimaryOnSurface } from "../../theme/classes";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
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

function part(name: string): HTMLElement {
  const found = result().querySelector<HTMLElement>(`[data-ask-result-${name}]`);
  if (found === null) throw new Error(`the result draws no ${name}`);
  return found;
}

function band(): HTMLElement {
  return part("headline").closest(".rounded-lg") as HTMLElement;
}

function gridParts(): Element[] {
  return [...(part("headline").parentElement as HTMLElement).children];
}

function instruction(): HTMLElement {
  const found = gridParts().find((node) => node.hasAttribute("data-ask-option-description"));
  if (!(found instanceof HTMLElement)) throw new Error("the band draws no chosen instruction");
  return found;
}

function listed(name: string): { description: string | null; label: string }[] {
  const list = within(result()).getByRole("list", { name });
  return within(list)
    .getAllByRole("listitem")
    .map((row) => ({
      description: row.querySelector("[data-ask-option-description]")?.textContent?.trim() ?? null,
      label: row.querySelector("[data-ask-option-label]")?.textContent?.trim() ?? "",
    }));
}

function bareRows(node: Element): string[] {
  return node.className.split(" ").filter((name) => name.startsWith("row-start-"));
}

const APPROVAL_CHOICES = [
  { description: "Approve this version of the document.", label: "Approve" },
  { description: "Say what must change before it can be approved.", label: "Request changes" },
];

test("an approval of two documents leads with who approved which versions and the chosen instruction; the other choice stands under Not chosen", async () => {
  const view = draw(approvalAsk("Approve", [SPEC, CHECKS]));
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You approved"));
    expect(words(band())).toMatch(
      /^You approved spec\.md v2 and verification\.md v1 Approve this version of the document\. \S.*$/
    );
    expect(band().className).toContain(askAnswerBand.main.approved.band);
    expect(listed("Not chosen")).toEqual([APPROVAL_CHOICES[1]]);
    expect(within(result()).queryByRole("list", { name: "Options" })).toBeNull();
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
    expect(gridParts()).toEqual([part("headline"), instruction(), part("note"), part("when")]);
    for (const node of gridParts().slice(1)) expect(bareRows(node)).toEqual([]);
    expect(within(band()).queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a request for changes says so over both documents, keeps its instruction and the note in the band, and the other choice under it", async () => {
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
      /^You requested changes spec\.md v2 and verification\.md v1 Say what must change before it can be approved\. Name the rollback path\. Say who signs off\. \S.*$/
    );
    expect(listed("Not chosen")).toEqual([APPROVAL_CHOICES[0]]);
  } finally {
    view.unmount();
  }
});

test("one choice names the chosen label in the headline and its instruction under it; the others stand under Not chosen", async () => {
  const view = draw(optionsAsk("Mirror first, for one more day."));
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You chose Mirror first"));
    expect(result().dataset.askResult).toBe("answered");
    expect(band().className).toContain(askAnswerBand.main.neutral.band);
    expect(words(instruction())).toBe("The ledger follows a day later.");
    expect(words(part("note"))).toBe("Mirror first, for one more day.");
    expect(part("note").className.split(" ")).toContain("mt-2");
    expect(listed("Not chosen")).toEqual([
      { description: "Move the ledger first.", label: "Ledger first" },
      { description: "Both in one window.", label: "Both at once" },
    ]);
    expect(within(result()).getAllByRole("list")).toHaveLength(1);
    expect(screen.queryByRole("img", { name: "Selected" })).toBeNull();
    expect(screen.queryByRole("button", { name: /other option/ })).toBeNull();
    expect(view.container.querySelector("[hidden]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the chosen instruction takes the band's quiet ink; the options not chosen take the muted ink, labels and instructions", async () => {
  const view = draw(optionsAsk(null));
  try {
    const list = await screen.findByRole("list", { name: "Not chosen" });
    for (const row of within(list).getAllByRole("listitem")) {
      const label = row.querySelector("[data-ask-option-label]")?.className.split(" ") ?? [];
      const description =
        row.querySelector("[data-ask-option-description]")?.className.split(" ") ?? [];
      expect(label).toEqual(expect.arrayContaining([textMutedOnSurface, "font-medium"]));
      expect(label).not.toContain(textPrimaryOnSurface);
      expect(description).toContain(textMutedOnSurface);
    }
    expect(instruction().className.split(" ")).toContain(askAnswerBand.main.quiet);
    expect(part("headline").className.split(" ")).toContain(askAnswerBand.main.ink);
    expect(screen.getByText("Not chosen").className.split(" ")).toEqual(
      expect.arrayContaining(["text-xs", textMutedOnSurface])
    );
    const row = list.closest(".mx-px");
    expect(row?.className.split(" ")).toEqual(expect.arrayContaining(["flex", "gap-2", "px-3"]));
    expect(row?.firstElementChild?.className.split(" ")).toEqual(
      expect.arrayContaining(["size-5", "shrink-0"])
    );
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
    const when = takeBack.closest("[data-ask-result-when]") as HTMLElement;
    expect(words(when)).toMatch(/^.+ · Change answer · Take back answer$/);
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

test("a label and its instruction are separate cells of one shared grid", async () => {
  const view = draw(optionsAsk(null));
  try {
    const list = await within(
      await screen.findByRole("list", { name: "Not chosen" })
    ).findAllByRole("listitem");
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
    expect(grid.className.split(" ")).toContain("grid-cols-[minmax(0,1fr)]");
    expect(grid.className).toContain(
      "@min-[30rem]/ask-options:grid-cols-[fit-content(40%)_minmax(0,1fr)]"
    );
    expect(grid.parentElement?.className).toContain("@container/ask-options");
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

test("a choice with no instruction is its label alone: nothing under the headline, and across both columns under Not chosen", async () => {
  const view = draw(
    answeredAsk({ answer: { at: AT, selected: ["Ship"], text: null, user: "alice" } })
  );
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("You chose Ship"));
    expect(listed("Not chosen")).toEqual([{ description: null, label: "Hold" }]);
    expect(gridParts().some((node) => node.hasAttribute("data-ask-option-description"))).toBe(
      false
    );
    const label = within(result())
      .getByRole("list", { name: "Not chosen" })
      .querySelector("[data-ask-option-label]");
    expect(label?.className.split(" ")).toContain("-col-end-1");
  } finally {
    view.unmount();
  }
});

test("a chosen label with a link stands once, in the headline, with its link and its marks", async () => {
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
    const link = within(part("headline")).getByRole("link", { name: "Read rollout plan" });
    expect(link.getAttribute("href")).toBe("https://example.com/rollout-plan");
    expect(within(view.container).getAllByRole("link", { name: "Read rollout plan" })).toHaveLength(
      1
    );
    expect(part("headline").querySelector("code")?.textContent).toBe("flags");
    expect(words(instruction())).toBe("Follow the plan.");
    expect(listed("Not chosen")).toEqual([{ description: "Wait a day.", label: "Hold" }]);
  } finally {
    view.unmount();
  }
});

test("a chosen label that is only a picture stands once, in the headline, named by its words", async () => {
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
    await within(part("headline")).findByRole("img", { name: "Deploy the canary" });
    expect(within(view.container).getAllByRole("img", { name: "Deploy the canary" })).toHaveLength(
      1
    );
    expect(words(part("headline"))).toBe("You chose");
    expect(part("headline").className.split(" ")).toEqual(
      expect.arrayContaining(["[&_img]:h-10", "[&_img]:w-auto"])
    );
    expect(listed("Not chosen")).toEqual([{ description: null, label: "Wait" }]);
  } finally {
    view.unmount();
  }
});

test("several choices count what was chosen of all, list the chosen in the band and the others under Not chosen, with no ticks", async () => {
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
    expect(band().contains(within(result()).getByRole("list", { name: "Chosen" }))).toBe(true);
    expect(listed("Chosen")).toEqual([
      { description: "Move the ledger first.", label: "Ledger first" },
      { description: "Both in one window.", label: "Both at once" },
    ]);
    expect(listed("Not chosen")).toEqual([
      { description: "The ledger follows a day later.", label: "Mirror first" },
      { description: "Wait for the next window.", label: "Neither yet" },
    ]);
    expect(screen.queryByRole("img", { name: "Selected" })).toBeNull();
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
    expect(within(result()).queryByRole("list")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a free answer beside options says who answered, keeps the words in the band and every option under Not chosen", async () => {
  const view = draw(
    answeredAsk({
      answer: { at: AT, selected: [], text: "After the freeze ends.", user: "alice" },
      options: [
        { description: "Move the ledger first.", label: "Ledger first" },
        { description: "Both in one window.", label: "Both at once" },
      ],
    }),
    "bob"
  );
  try {
    await waitFor(() => expect(words(part("headline"))).toBe("alice answered"));
    expect(words(part("note"))).toBe("After the freeze ends.");
    expect(part("note").className.split(" ")).not.toContain("mt-2");
    expect(gridParts().some((node) => node.hasAttribute("data-ask-option-description"))).toBe(
      false
    );
    expect(listed("Not chosen")).toEqual([
      { description: "Move the ledger first.", label: "Ledger first" },
      { description: "Both in one window.", label: "Both at once" },
    ]);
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
    expect(gridParts()).toEqual([part("headline"), instruction(), part("note"), line]);
    for (const node of gridParts().slice(1)) expect(bareRows(node)).toEqual([]);
    const narrow = line.className.split(" ");
    expect(narrow).toContain("col-start-1");
    expect(narrow).not.toContain("whitespace-nowrap");
    expect(narrow).toEqual(
      expect.arrayContaining([
        "@min-[30rem]/ask-result:row-start-1",
        "@min-[30rem]/ask-result:col-start-2",
      ])
    );
    const grid = part("headline").parentElement as HTMLElement;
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
    for (const node of gridParts().slice(1)) expect(bareRows(node)).toEqual([]);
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
