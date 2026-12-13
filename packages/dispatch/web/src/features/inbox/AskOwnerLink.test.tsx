import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { plannerAgentRow } from "../threads/replies-fixture";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { issueAsk } from "./inbox-fixture";

const LONG_TITLE =
  "The sandbox tree checkpoint fences and the node release that follows them on the cluster";

// Owners with a reference hover card need no second tooltip. Phone-strip owners and session
// names retain their full text in a foundation tooltip when the visible name is shortened.
async function expectTooltip(trigger: HTMLElement, words: string): Promise<void> {
  const user = userEvent.setup();
  expect(trigger).not.toHaveAttribute("title");
  await user.hover(trigger);
  expect((await screen.findByRole("tooltip")).textContent).toBe(words);
  await user.unhover(trigger);
}

test("an issue owner opens the issue's hover card, carries no title, and cuts only its title; the key stays whole", () => {
  const view = render(
    <MemoryRouter>
      <AskOwnerLink owner={{ issue: { key: "CORE-12", title: LONG_TITLE } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link");
    expect(link.getAttribute("data-dispatch-ref")).toContain("CORE-12");
    expect(link.hasAttribute("title")).toBe(false);
    expect(link.querySelector("[title]")).toBeNull();
    expect(link.querySelector<HTMLElement>(".truncate")?.textContent).toBe(LONG_TITLE);
    // The key is its own element, never the one that shortens.
    const key = link.querySelector<HTMLElement>(".shrink-0");
    expect(key?.textContent).toBe("CORE-12");
    expect(key?.classList.contains("truncate")).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a phone strip's issue owner has hidden floor and minimum measures and keeps its whole name and tooltip", async () => {
  const key = "INFRAXYZ-1";
  const fullName = `${key} ${LONG_TITLE}`;
  const view = render(
    <MemoryRouter>
      <AskOwnerLink fitStrip owner={{ issue: { key, title: LONG_TITLE } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link", { name: fullName });
    expect(link.textContent).toBe(`${key}${LONG_TITLE}`);
    await expectTooltip(link, fullName);
    expect(link.parentElement?.querySelector(':scope > [data-strip-size="INF…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(link.parentElement?.querySelector(':scope > [data-strip-size="I…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(link.querySelector('[data-strip-size="T…"]')).toHaveAttribute("aria-hidden", "true");
  } finally {
    view.unmount();
  }
});

test("a phone strip keeps an opening emoji whole in both owner measures", () => {
  const view = render(
    <MemoryRouter>
      <AskOwnerLink fitStrip owner={{ issue: { key: "🚀 Launch", title: "" } }} />
    </MemoryRouter>
  );
  try {
    const sizes = [...view.container.querySelectorAll("[data-strip-size]")].map((measure) =>
      measure.getAttribute("data-strip-size")
    );
    expect(sizes).toEqual(["🚀…", "🚀 L…"]);
  } finally {
    view.unmount();
  }
});

test("a short phone owner key measures its whole width and one-character minimum without adding text", async () => {
  const key = "TSK-4";
  const view = render(
    <MemoryRouter>
      <AskOwnerLink fitStrip owner={{ issue: { key, title: LONG_TITLE } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link", { name: `${key} ${LONG_TITLE}` });
    expect(view.container.querySelector('[data-strip-size="TSK-4"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(link.parentElement?.querySelector(':scope > [data-strip-size="T…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(view.container.querySelector('[data-strip-size="TSK…"]')).toBeNull();
    expect(view.container.textContent).toBe(`${key}${LONG_TITLE}`);
    await expectTooltip(link, `${key} ${LONG_TITLE}`);
  } finally {
    view.unmount();
  }
});

test("a phone strip's document owner measures its floor and minimum and keeps the whole label", async () => {
  const fullName = "CORE · Nightly ledger replay";
  const view = render(
    <MemoryRouter>
      <AskOwnerLink
        fitStrip
        owner={{ document: { name: "Nightly ledger replay", project: "CORE", slug: "runbook" } }}
      />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link", { name: fullName });
    await expectTooltip(link, fullName);
    expect(view.container.querySelector('[data-strip-size="COR…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(view.container.querySelector('[data-strip-size="C…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
  } finally {
    view.unmount();
  }
});

test("a phone strip with no owner measures the floor and minimum of Document ask", async () => {
  const view = render(
    <InboxOwnerLink
      ask={issueAsk({ issue: undefined, issue_key: null })}
      fitStrip
      rowOwner={false}
    />
  );
  try {
    const fallback = view.getByText("Document ask");
    expect(fallback).toHaveTextContent("Document ask");
    expect(fallback).not.toHaveAttribute("tabindex");
    const user = userEvent.setup();
    await user.hover(fallback);
    expect(screen.queryByRole("tooltip")).toBeNull();
    await user.unhover(fallback);
    await user.tab();
    expect(document.activeElement).toBe(document.body);
    expect(view.container.querySelector('[data-strip-size="Doc…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(view.container.querySelector('[data-strip-size="D…"]')).toHaveAttribute(
      "aria-hidden",
      "true"
    );
    expect(view.queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a document owner opens the document's hover card and carries no title", () => {
  const name = "Runbook for the nightly ledger replay and the audit export that follows it";
  const view = render(
    <MemoryRouter>
      <AskOwnerLink owner={{ document: { name, project: "CORE", slug: "runbook" } }} />
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link");
    expect(link.getAttribute("data-dispatch-ref")).toContain("runbook");
    expect(link.hasAttribute("title")).toBe(false);
    expect(link.querySelector("[title]")).toBeNull();
    expect(link.querySelector<HTMLElement>("span.truncate")?.textContent).toBe(`CORE · ${name}`);
  } finally {
    view.unmount();
  }
});

test("an Agent row's owner opens no hover card and keeps its whole session name in a tooltip", async () => {
  const sessionName = "Reviewing PR #1489 production-check screen fixes at 390px";
  const view = render(
    <MemoryRouter>
      <ThreadOwnerLine
        className="truncate text-sm"
        thread={plannerAgentRow({ session: { id: "planner", name: sessionName } })}
      />
    </MemoryRouter>
  );
  try {
    const owner = view.getByText(sessionName);
    await expectTooltip(owner, sessionName);
    expect(owner.closest("[data-dispatch-ref]")).toBeNull();
  } finally {
    view.unmount();
  }
});
