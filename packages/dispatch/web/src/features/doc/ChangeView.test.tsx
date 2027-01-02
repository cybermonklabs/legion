import { expect, test } from "bun:test";
import { render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { ChangeView } from "./ChangeView";

function marks(block: Element | null): (string | null)[] {
  return Array.from(block?.querySelectorAll("del, ins") ?? []).map((mark) => mark.textContent);
}

function blocks(container: HTMLElement): [string | null, string | null][] {
  return Array.from(container.querySelectorAll("[data-change]")).map((block) => [
    block.getAttribute("data-change"),
    block.textContent,
  ]);
}

test("a word change inside a paragraph marks the words alone", () => {
  const view = render(
    <ChangeView
      after="The plan ships behind a canary today."
      before="The plan ships behind a flag today."
    />
  );
  try {
    const changed = within(view.container).getByTestId("change-view").firstElementChild;
    expect(changed?.getAttribute("data-change")).toBe("changed");
    expect(marks(changed)).toEqual(["flag", "canary"]);
    expect(changed?.textContent).toBe("The plan ships behind a flagcanary today.");
  } finally {
    view.unmount();
  }
});

test("a paragraph only the later version holds is added", () => {
  const view = render(
    <ChangeView
      after={"# Plan\n\nOne paragraph.\n\nA second paragraph.\n"}
      before={"# Plan\n\nOne paragraph.\n"}
    />
  );
  try {
    expect(blocks(view.container)).toEqual([
      ["unchanged", "# Plan"],
      ["unchanged", "One paragraph."],
      ["added", "A second paragraph."],
    ]);
    const added = view.container.querySelector('[data-change="added"]');
    expect(added?.querySelector("ins")?.textContent).toBe("A second paragraph.");
  } finally {
    view.unmount();
  }
});

test("a paragraph only the earlier version holds is struck through where it stood", () => {
  const view = render(
    <ChangeView
      after={"First paragraph.\n\nThird paragraph.\n"}
      before={"First paragraph.\n\nSecond paragraph.\n\nThird paragraph.\n"}
    />
  );
  try {
    expect(blocks(view.container)).toEqual([
      ["unchanged", "First paragraph."],
      ["removed", "Second paragraph."],
      ["unchanged", "Third paragraph."],
    ]);
    const removed = view.container.querySelector('[data-change="removed"] del');
    expect(removed?.className).toContain("line-through");
  } finally {
    view.unmount();
  }
});

test("a list item moved inside its list marks the item alone", () => {
  const view = render(
    <ChangeView
      after={"- Beta\n- Gamma\n- Delta\n- Alpha\n"}
      before={"- Alpha\n- Beta\n- Gamma\n- Delta\n"}
    />
  );
  try {
    const list = view.container.querySelector("[data-change]");
    expect(list?.getAttribute("data-change")).toBe("changed");
    expect(blocks(view.container).length).toBe(1);
    expect(marks(list)).toEqual(["Alpha\n- ", "\n- Alpha"]);
    expect(list?.textContent).toContain("Beta\n- Gamma\n- Delta");
  } finally {
    view.unmount();
  }
});

test("a changed table row marks the cell that changed, the table staying one block", () => {
  const header = "| Region | Wave |\n| --- | --- |\n";
  const view = render(
    <ChangeView after={`${header}| West | 2 |\n`} before={`${header}| West | 1 |\n`} />
  );
  try {
    const table = view.container.querySelector("[data-change]");
    expect(table?.getAttribute("data-change")).toBe("changed");
    expect(blocks(view.container).length).toBe(1);
    expect(marks(table)).toEqual(["1", "2"]);
    expect(table?.textContent).toContain("| Region | Wave |");
  } finally {
    view.unmount();
  }
});

test("a run of unchanged blocks folds behind one control, a block of context on each side", async () => {
  const user = userEvent.setup();
  const body = "\n\nA.\n\nB.\n\nC.\n\nD.\n\n";
  const view = render(
    <ChangeView after={`First changed.${body}Last changed.\n`} before={`First.${body}Last.\n`} />
  );
  try {
    const card = within(view.container).getByTestId("change-view");
    expect(blocks(view.container)).toEqual([
      ["changed", "First changed."],
      ["unchanged", "A."],
      ["unchanged", "D."],
      ["changed", "Last changed."],
    ]);

    const show = within(card).getByRole("button", { name: "Show 2 unchanged blocks" });
    await user.click(show);
    expect(blocks(view.container)).toEqual([
      ["changed", "First changed."],
      ["unchanged", "A."],
      ["unchanged", "B."],
      ["unchanged", "C."],
      ["unchanged", "D."],
      ["changed", "Last changed."],
    ]);

    const hide = within(card).getByRole("button", { name: "Hide 2 unchanged blocks" });
    await user.click(hide);
    expect(blocks(view.container).length).toBe(4);
  } finally {
    view.unmount();
  }
});

test("the heading of the section a change sits in is drawn while the heading itself is folded", async () => {
  const user = userEvent.setup();
  const body = "# Plan\n\nIntro.\n\n## Rollout\n\nAlpha.\n\nBeta.\n\nGamma.\n\n";
  const view = render(<ChangeView after={`${body}Delta changed.\n`} before={`${body}Delta.\n`} />);
  try {
    const card = within(view.container).getByTestId("change-view");
    expect(within(card).getByTestId("change-section").textContent).toBe("## Rollout");
    expect(blocks(view.container)).toEqual([
      ["unchanged", "Gamma."],
      ["changed", "Delta changed."],
    ]);

    await user.click(within(card).getByRole("button", { name: "Show 5 unchanged blocks" }));
    expect(within(card).queryByTestId("change-section")).not.toBeInTheDocument();
    expect(blocks(view.container).map(([change]) => change)).toEqual([
      "unchanged",
      "unchanged",
      "unchanged",
      "unchanged",
      "unchanged",
      "unchanged",
      "changed",
    ]);
  } finally {
    view.unmount();
  }
});

test("two versions that hold the same text show the document, unmarked and unfolded", () => {
  const document = "# Plan\n\nAlpha.\n\nBeta.\n\nGamma.\n\nDelta.\n";
  const view = render(<ChangeView after={document} before={document} />);
  try {
    const card = within(view.container).getByTestId("change-view");
    expect(blocks(view.container).map(([change]) => change)).toEqual([
      "unchanged",
      "unchanged",
      "unchanged",
      "unchanged",
      "unchanged",
    ]);
    expect(card.querySelector("ins, del")).toBeNull();
    expect(within(card).queryByRole("button")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

const ANSWERED =
  ' state="answered" answered_by="bob" answered_at="2026-11-16T09:00:00Z" selected="[&#x22;Ship&#x22;]" answer="Ship it: state=&#x22;open&#x22; {now}." copied_from="ask-1" copied_from_document="dispatch://CORE-1/spec"';

function askText(stored: string, question: string): string {
  const opening = `:::ask{#q1 urgency="high"${stored} multiple="false"}`;
  return [
    opening,
    question,
    "",
    "- Ship",
    "- Hold",
    ":::",
    "",
    `> ${opening}`,
    `> ${question}`,
    "> :::",
    "",
    `- ${opening}`,
    `  ${question}`,
    "  :::",
    "",
    `[^note]: ${opening}`,
    `    ${question}`,
    "    :::",
    "",
  ].join("\n");
}

test.each([
  { after: ANSWERED, before: "", name: "answered" },
  { after: "", before: ANSWERED, name: "opened again" },
  { after: ANSWERED, before: ' state="resolved"', name: "answered after it was resolved" },
])(
  "a question $name between two versions is no change, and an edit of it shows its words alone",
  ({ after, before }) => {
    const asked = "Should we ship today?";
    const same = render(
      <ChangeView after={askText(after, asked)} before={askText(before, asked)} />
    );
    try {
      const shown = blocks(same.container);
      expect(shown.map(([change]) => change)).toEqual(Array(4).fill("unchanged"));
      expect(shown[0]?.[1]).toBe(askText("", asked).split("\n\n>")[0]);
    } finally {
      same.unmount();
    }
    const edited = render(
      <ChangeView
        after={askText(after, "Should we ship on Friday?")}
        before={askText(before, asked)}
      />
    );
    try {
      const shown = [...edited.container.querySelectorAll("[data-change]")];
      expect(shown.map((block) => block.getAttribute("data-change"))).toEqual(
        Array(4).fill("changed")
      );
      for (const block of shown) {
        expect(marks(block)).toEqual(["today", "on Friday"]);
        expect(block.textContent).toContain('{#q1 urgency="high" multiple="false"}');
      }
    } finally {
      edited.unmount();
    }
  }
);

test.each([
  {
    name: "a code block",
    quoted: (state: string) => `\`\`\`\n:::ask{#q1 state="${state}"}\nShip?\n:::\n\`\`\`\n`,
  },
  {
    name: "a footnote's code block",
    quoted: (state: string) =>
      `Text[^f].\n\n[^f]: \`\`\`\n    :::ask{#q1 state="${state}"}\n    Ship?\n    :::\n    \`\`\`\n`,
  },
])(
  "a question's opening line that $name quotes is text, so a change of its state shows",
  ({ quoted }) => {
    const view = render(<ChangeView after={quoted("answered")} before={quoted("open")} />);
    try {
      expect(marks(view.container.querySelector('[data-change="changed"]'))).toEqual([
        "open",
        "answered",
      ]);
    } finally {
      view.unmount();
    }
  }
);

test("a question after a footnote's code block is unchanged when its state alone changes", () => {
  const text = (state: string) =>
    `Text[^f].\n\n[^f]: \`\`\`\n    sample\n    \`\`\`\n\n:::ask{#q1 urgency="med"${state}}\nShip?\n:::\n`;
  const view = render(
    <ChangeView after={text(' state="answered" answered_by="bob"')} before={text("")} />
  );
  try {
    expect(blocks(view.container).map(([change]) => change)).toEqual(Array(3).fill("unchanged"));
  } finally {
    view.unmount();
  }
});
